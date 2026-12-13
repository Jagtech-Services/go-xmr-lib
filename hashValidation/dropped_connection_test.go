package hashValidation

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

// droppingDaemon is a randomx-service stand-in on a bare listener, so that
// the test decides what happens to each connection. It answers POST /seed
// with 204 and POST /hash with stubHashHex, except for the requests that drop
// picks: it reads such a request to its end and then closes the connection
// without answering.
//
// A client sees the same from a real randomx-service when it sends a request
// on a kept-alive connection just as the service closes that connection for
// being idle: the request is written without an error, and reading the answer
// finds the connection closed.
type droppingDaemon struct {
	ln   net.Listener
	drop func(conn, request int) bool

	mu    sync.Mutex
	conns []net.Conn
	seen  []string
	keys  []string // requests that arrived with an idempotency key header
	wg    sync.WaitGroup
}

// newDroppingDaemon starts a droppingDaemon. drop is asked about every
// request, with the number of its connection and its number on that
// connection, both counted from 1.
func newDroppingDaemon(t *testing.T, drop func(conn, request int) bool) *droppingDaemon {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &droppingDaemon{ln: ln, drop: drop}
	d.wg.Add(1)
	go d.accept()
	t.Cleanup(func() {
		_ = ln.Close()
		d.mu.Lock()
		for _, c := range d.conns {
			_ = c.Close()
		}
		d.mu.Unlock()
		d.wg.Wait()
	})
	return d
}

func (d *droppingDaemon) url() string { return "http://" + d.ln.Addr().String() }

func (d *droppingDaemon) accept() {
	defer d.wg.Done()
	for n := 1; ; n++ {
		c, err := d.ln.Accept()
		if err != nil {
			return // the listener was closed
		}
		d.mu.Lock()
		d.conns = append(d.conns, c)
		d.mu.Unlock()
		d.wg.Add(1)
		go d.serve(c, n)
	}
}

func (d *droppingDaemon) serve(c net.Conn, conn int) {
	defer d.wg.Done()
	defer c.Close()
	br := bufio.NewReader(c)
	for n := 1; ; n++ {
		req, err := http.ReadRequest(br)
		if err != nil {
			return // the client closed the connection, or the test ended
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		// Recorded before the answer or the close, so that the test, which
		// looks after its call returned, sees every request of that call.
		line := fmt.Sprintf("connection %d: %s %s %x", conn, req.Method, req.URL.Path, body)
		d.mu.Lock()
		d.seen = append(d.seen, line)
		for name := range req.Header {
			if name == "Idempotency-Key" || name == "X-Idempotency-Key" {
				d.keys = append(d.keys, line)
			}
		}
		d.mu.Unlock()
		if d.drop(conn, n) {
			// The whole request has been read, so closing sends a plain
			// end of stream and not a reset.
			return
		}
		switch req.URL.Path {
		case "/seed":
			_, err = io.WriteString(c, "HTTP/1.1 204 No Content\r\n\r\n")
		case "/hash":
			_, err = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(stubHashHex), stubHashHex)
		default:
			_, err = io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
		}
		if err != nil {
			return
		}
	}
}

// check fails the test unless the daemon got exactly the requests in want,
// in that order, and none of them with an idempotency key header: the mark
// that lets net/http repeat a request is for the client only and must not be
// sent.
func (d *droppingDaemon) check(t *testing.T, want []string) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Equal(d.seen, want) {
		t.Errorf("the daemon got\n%q\nwant\n%q", d.seen, want)
	}
	if len(d.keys) != 0 {
		t.Errorf("requests with an idempotency key header: %q", d.keys)
	}
}

// randomx-service closes a keep-alive connection that has been idle for 5
// seconds, and the verifier keeps idle connections for longer. A request sent
// on such a connection just as the service closes it used to fail with the
// transport's error, although nothing was wrong with the service or the
// request: net/http sends a POST again by itself only if the request is
// marked as safe to repeat. /hash and /seed are, and the verifier now says
// so.
func TestRequestIsSentAgainWhenServerDropsReusedConnection(t *testing.T) {
	seedA := bytes.Repeat([]byte{0xa1}, 32)
	seedB := bytes.Repeat([]byte{0xb2}, 32)
	blob := []byte("hashing blob")
	wantHash, err := hex.DecodeString(stubHashHex)
	if err != nil {
		t.Fatal(err)
	}
	// Every case first pushes seedA, which opens connection 1 and leaves it
	// idle in the verifier's pool. The daemon drops the next request on it.
	secondOnFirstConnection := func(conn, request int) bool { return conn == 1 && request == 2 }
	pushA := fmt.Sprintf("connection 1: POST /seed %x", seedA)

	t.Run("hash", func(t *testing.T) {
		d := newDroppingDaemon(t, secondOnFirstConnection)
		v := newDroppedConnectionVerifier(t, d)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := v.NewSeedWithContext(ctx, seedA); err != nil {
			t.Fatalf("NewSeedWithContext: %v", err)
		}
		got, err := v.HashWithContext(ctx, blob, seedA)
		if err != nil {
			t.Fatalf("HashWithContext on a connection the daemon closed: %v", err)
		}
		if !bytes.Equal(got, wantHash) {
			t.Errorf("hash = %x, want %x", got, wantHash)
		}
		d.check(t, []string{
			pushA,
			fmt.Sprintf("connection 1: POST /hash %x", blob), // dropped
			fmt.Sprintf("connection 2: POST /hash %x", blob),
		})
	})

	t.Run("seed", func(t *testing.T) {
		d := newDroppingDaemon(t, secondOnFirstConnection)
		v := newDroppedConnectionVerifier(t, d)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := v.NewSeedWithContext(ctx, seedA); err != nil {
			t.Fatalf("NewSeedWithContext: %v", err)
		}
		if err := v.NewSeedWithContext(ctx, seedB); err != nil {
			t.Fatalf("NewSeedWithContext on a connection the daemon closed: %v", err)
		}
		// The verifier took the second answer as the push of seedB: a hash
		// with seedB does not push it again.
		if _, err := v.HashWithContext(ctx, blob, seedB); err != nil {
			t.Fatalf("HashWithContext: %v", err)
		}
		d.check(t, []string{
			pushA,
			fmt.Sprintf("connection 1: POST /seed %x", seedB), // dropped
			fmt.Sprintf("connection 2: POST /seed %x", seedB),
			fmt.Sprintf("connection 2: POST /hash %x", blob),
		})
	})

	// The mark is on the request, so a transport from the caller repeats it
	// too.
	t.Run("hash, with the caller's transport", func(t *testing.T) {
		d := newDroppingDaemon(t, secondOnFirstConnection)
		transport := http.DefaultTransport.(*http.Transport).Clone()
		t.Cleanup(transport.CloseIdleConnections)
		v := NewRXVerifierWithTransport(d.url(), DefaultRXVerifierTimeout, transport)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := v.NewSeedWithContext(ctx, seedA); err != nil {
			t.Fatalf("NewSeedWithContext: %v", err)
		}
		got, err := v.HashWithContext(ctx, blob, seedA)
		if err != nil {
			t.Fatalf("HashWithContext on a connection the daemon closed: %v", err)
		}
		if !bytes.Equal(got, wantHash) {
			t.Errorf("hash = %x, want %x", got, wantHash)
		}
		d.check(t, []string{
			pushA,
			fmt.Sprintf("connection 1: POST /hash %x", blob), // dropped
			fmt.Sprintf("connection 2: POST /hash %x", blob),
		})
	})

	// The request is sent again only because the connection had been used
	// before. A connection opened for the request that fails in the same
	// way is the daemon's failure, and the caller gets it.
	t.Run("a new connection that is dropped too is an error", func(t *testing.T) {
		d := newDroppingDaemon(t, func(conn, request int) bool {
			return secondOnFirstConnection(conn, request) || conn == 2
		})
		v := newDroppedConnectionVerifier(t, d)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := v.NewSeedWithContext(ctx, seedA); err != nil {
			t.Fatalf("NewSeedWithContext: %v", err)
		}
		got, err := v.HashWithContext(ctx, blob, seedA)
		var status *StatusError
		if err == nil || errors.As(err, &status) || ctx.Err() != nil {
			t.Fatalf("HashWithContext = %x, %v; want the transport's error", got, err)
		}
		d.check(t, []string{
			pushA,
			fmt.Sprintf("connection 1: POST /hash %x", blob), // dropped
			fmt.Sprintf("connection 2: POST /hash %x", blob), // dropped
		})
	})
}

// newDroppedConnectionVerifier returns a verifier for d with the default
// transport, whose idle connections are closed when the test ends.
func newDroppedConnectionVerifier(t *testing.T, d *droppingDaemon) *RXVerifier {
	t.Helper()
	v := NewRXVerifier(d.url())
	t.Cleanup(v.httpSession.CloseIdleConnections)
	return v
}
