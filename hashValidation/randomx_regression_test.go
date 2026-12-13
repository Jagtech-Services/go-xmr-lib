package hashValidation

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeDaemon models the parts of randomx-service that matter for seed
// handling: one global seed, 403 until seeded, 422 on a RandomX-Seed mismatch.
type fakeDaemon struct {
	mu        sync.Mutex
	seed      []byte
	seedPosts atomic.Int64
	srv       *httptest.Server
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{}
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		d.seedPosts.Add(1)
		d.mu.Lock()
		d.seed = b
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/hash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		d.mu.Lock()
		seed := d.seed
		d.mu.Unlock()
		switch {
		case seed == nil:
			w.WriteHeader(http.StatusForbidden)
		case r.Header.Get("RandomX-Seed") != hex.EncodeToString(seed):
			w.WriteHeader(http.StatusUnprocessableEntity)
		default:
			_, _ = w.Write([]byte(stubHashHex))
		}
	})
	d.srv = httptest.NewServer(mux)
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeDaemon) setSeed(seed []byte) {
	d.mu.Lock()
	d.seed = seed
	d.mu.Unlock()
}

// An unmapped status used to come back as (nil, nil), which a caller comparing
// hashes reads as "invalid share".
func TestHashUnexpectedStatusIsAnError(t *testing.T) {
	for _, code := range []int{404, 429, 500, 502, 503, 204} {
		v := NewRXVerifier(statusDaemon(t, code, "").URL)
		v.SetCurrentSeed([]byte("seed"))
		hash, err := v.HashWithContext(context.Background(), []byte("input"), []byte("seed"))
		if hash != nil || !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("status %d: hash=%x err=%v, want nil hash and ErrInvalidResponse", code, hash, err)
		}
		var se *StatusError
		if !errors.As(err, &se) || se.StatusCode != code || se.Op != "hash" {
			t.Fatalf("status %d: err=%#v, want *StatusError carrying the code", code, err)
		}
	}
}

func TestHashBodyMustBeA32ByteHash(t *testing.T) {
	cases := map[string]bool{
		stubHashHex:                  true,
		stubHashHex + "\n":           true,
		"":                           false,
		"abcd":                       false,
		stubHashHex + "00":           false,
		"zz" + stubHashHex[2:]:       false,
		string(make([]byte, 100000)): false,
	}
	for body, ok := range cases {
		v := NewRXVerifier(statusDaemon(t, http.StatusOK, body).URL)
		v.SetCurrentSeed([]byte("seed"))
		hash, err := v.HashWithContext(context.Background(), []byte("input"), []byte("seed"))
		if ok {
			if err != nil || len(hash) != HashSize {
				t.Fatalf("body len %d: hash=%x err=%v, want a %d byte hash", len(body), hash, err, HashSize)
			}
			continue
		}
		if hash != nil || !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("body len %d: hash=%x err=%v, want nil hash and ErrInvalidResponse", len(body), hash, err)
		}
	}
}

// Deterministic request errors must not trigger a reseed-and-retry.
func TestHashDoesNotRetryRequestErrors(t *testing.T) {
	for code, want := range map[int]error{400: ErrInvalidBody, 413: ErrPayloadTooLarge, 415: ErrBadHeader} {
		var requests atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(code)
		}))
		v := NewRXVerifier(srv.URL)
		v.SetCurrentSeed([]byte("seed"))
		if _, err := v.HashWithContext(context.Background(), []byte("input"), []byte("seed")); !errors.Is(err, want) {
			t.Fatalf("status %d: err=%v, want %v", code, err, want)
		}
		if n := requests.Load(); n != 1 {
			t.Fatalf("status %d: %d requests, want exactly 1", code, n)
		}
		srv.Close()
	}
}

// If anything else reseeds the daemon, the cache still says "matches" and the
// daemon answers 422. That used to persist until the chain seed changed.
func TestHashSelfHealsAfterSeedMismatch(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	seed := []byte("seed-A")
	if _, err := v.HashWithContext(context.Background(), []byte("input"), seed); err != nil {
		t.Fatalf("first hash: %v", err)
	}
	d.setSeed([]byte("seed-B")) // another client reseeds the daemon
	hash, err := v.HashWithContext(context.Background(), []byte("input"), seed)
	if err != nil || len(hash) != HashSize {
		t.Fatalf("hash after foreign reseed: hash=%x err=%v", hash, err)
	}
	if n := d.seedPosts.Load(); n != 2 {
		t.Fatalf("%d POST /seed, want 2 (initial + one heal)", n)
	}
}

// N workers that all need the same reseed must produce one POST /seed, not N:
// /seed is exclusive on the daemon and stalls every hash while it runs.
func TestReseedIsSingleFlight(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	seed := []byte("seed-A")
	run := func() {
		var wg sync.WaitGroup
		for i := 0; i < 64; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := v.HashWithContext(context.Background(), []byte("input"), seed); err != nil {
					t.Errorf("hash: %v", err)
				}
			}()
		}
		wg.Wait()
	}
	run()
	if n := d.seedPosts.Load(); n != 1 {
		t.Fatalf("cold start: %d POST /seed, want 1", n)
	}
	d.setSeed(nil) // daemon restart: every in-flight worker sees 403
	run()
	if n := d.seedPosts.Load(); n != 2 {
		t.Fatalf("after daemon restart: %d POST /seed in total, want 2", n)
	}
}

func TestReseedWaiterHonoursContext(t *testing.T) {
	v := NewRXVerifier("http://127.0.0.1:1")
	v.reseedLock <- struct{}{} // someone else is mid-reseed
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.NewSeedWithContext(ctx, []byte("seed")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
}

func TestSeedIsCopied(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	buf := []byte("seed-A")
	v.SetCurrentSeed(buf)
	buf[5] = 'B'
	if got := string(v.CurrentSeed()); got != "seed-A" {
		t.Fatalf("SetCurrentSeed aliased the caller's buffer: cache is %q", got)
	}
	buf = []byte("seed-C")
	if err := v.NewSeedWithContext(context.Background(), buf); err != nil {
		t.Fatal(err)
	}
	buf[5] = 'D'
	if got := string(v.CurrentSeed()); got != "seed-C" {
		t.Fatalf("NewSeedWithContext aliased the caller's buffer: cache is %q", got)
	}
}

func TestEmptySeedIsRejected(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	defer srv.Close()
	v := NewRXVerifier(srv.URL)
	if _, err := v.HashWithContext(context.Background(), []byte("input"), nil); !errors.Is(err, ErrEmptySeed) {
		t.Fatalf("Hash err=%v, want ErrEmptySeed", err)
	}
	if err := v.NewSeedWithContext(context.Background(), []byte{}); !errors.Is(err, ErrEmptySeed) {
		t.Fatalf("NewSeed err=%v, want ErrEmptySeed", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d requests sent for an empty seed, want 0", n)
	}
}

func TestInfoRejectsNonOKStatus(t *testing.T) {
	v := NewRXVerifier(statusDaemon(t, http.StatusBadGateway, "<html>bad gateway</html>").URL)
	if _, err := v.InfoWithContext(context.Background()); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("err=%v, want ErrInvalidResponse", err)
	}
}

func TestCheckAlgorithm(t *testing.T) {
	v := NewRXVerifier(newStubDaemon(t).URL) // the stub reports rx/0
	if err := v.CheckAlgorithm(context.Background(), AlgorithmRX0); err != nil {
		t.Fatalf("rx/0 against an rx/0 daemon: %v", err)
	}
	if err := v.CheckAlgorithm(context.Background(), AlgorithmRX2); !errors.Is(err, ErrAlgorithmMismatch) {
		t.Fatalf("rx/2 against an rx/0 daemon: err=%v, want ErrAlgorithmMismatch", err)
	}
}

// Reference vectors from tevador/RandomX src/tests/tests.cpp (v2.0.1).
// Key and input are the literal strings; hashes are hex.
var referenceVectors = []struct {
	key, input string
	hexInput   bool
	rx0, rx2   string
}{
	{"test key 000", "This is a test", false,
		"639183aae1bf4c9a35884cb46b09cad9175f04efd7684e7262a0ac1c2f0b4e3f",
		"22ec6b861b3eb23686b2efbad69513c967ecfce80983df66c9c5b4fbfb4cdb6f"},
	{"test key 000", "Lorem ipsum dolor sit amet", false,
		"300a0adb47603dedb42228ccb2b211104f4da45af709cd7547cd049e9489c969",
		"9e2c772c12fd48f93c14c97fdc89d556264d9100597023f44d9163e279012ecf"},
	{"test key 000", "sed do eiusmod tempor incididunt ut labore et dolore magna aliqua", false,
		"c36d4ed4191e617309867ed66a443be4075014e2b061bcdaf9ce7b721d2b77a8",
		"4d6b063a1a603751d525f18a171336a4002f2f06df6c17e4b25fe17e17796e42"},
	{"test key 001", "sed do eiusmod tempor incididunt ut labore et dolore magna aliqua", false,
		"e9ff4503201c0c2cca26d285c93ae883f9b1d30c9eb240b820756f2d5a7905fc",
		"97024134686ce27d362ea8d86d8ef16483ac272abdabd46ef13359400777fe5e"},
	{"test key 001", "0b0b98bea7e805e0010a2126d287a2a0cc833d312cb786385a7c2f9de69d25537f584a9bc9977b00000000666fd8753bf61a8631f12984e3fd44f4014eca629276817b56f32e9b68bd82f416", true,
		"c56414121acda1713c2f2a819d8ae38aed7c80c35c2a769298d34f03833cd5f1",
		"c8e92c5f7c1946fecf06bc382b92e3111da38ee3e6a5ad90704e1a9d8aaf6e76"},
}

// The upstream "Commitment test": commitment of the rx/2 hash of the first
// reference vector.
func TestCommitmentReferenceVector(t *testing.T) {
	hash, _ := hex.DecodeString(referenceVectors[0].rx2)
	got, err := Commitment([]byte(referenceVectors[0].input), hash)
	if err != nil {
		t.Fatal(err)
	}
	const want = "133be717399046b03ae82ce8ddd9d1ee4d3ea7fca03a50dec09b6848cbb98e18"
	if hex.EncodeToString(got[:]) != want {
		t.Fatalf("Commitment = %x, want %s", got, want)
	}
}

// TestReferenceVectorsAgainstLiveDaemon checks the reference vectors against a
// real randomx-service: for its default variant with no choice made, and, if
// the daemon selects the variant per request, for every variant it offers.
// The same test therefore covers an upstream rx/0 daemon and the Jagtech fork.
//
// Set RANDOMX_SERVICE_ADDR to run it. It reseeds the daemon, so do not point
// it at one that is serving production traffic. Set RANDOMX_REQUIRE_ALGORITHMS
// to a comma separated list (for example "rx/0,rx/2") to fail unless the
// daemon offers all of them, so a CI job cannot silently test less than it
// meant to.
func TestReferenceVectorsAgainstLiveDaemon(t *testing.T) {
	addr := os.Getenv("RANDOMX_SERVICE_ADDR")
	if addr == "" {
		t.Skip("RANDOMX_SERVICE_ADDR not set; skipping RandomX reference vectors against a live randomx-service")
	}
	ctx := context.Background()
	v := NewRXVerifier(addr)
	info, err := v.InfoWithContext(ctx)
	if err != nil {
		t.Fatalf("randomx-service at %s is not reachable: %v", addr, err)
	}
	t.Logf("daemon %s: default %q, offers %q, %d seed slot(s)", info.RandomxService, info.Algorithm, info.Algorithms, info.SeedSlots)
	if require := os.Getenv("RANDOMX_REQUIRE_ALGORITHMS"); require != "" {
		for _, alg := range strings.Split(require, ",") {
			if !info.Supports(strings.TrimSpace(alg)) {
				t.Fatalf("daemon does not offer %q (it offers %q)", alg, info.Algorithms)
			}
		}
	}
	if _, err := v.AdoptSeedSlots(ctx); err != nil {
		t.Fatal(err)
	}

	want := func(i int, algorithm string) string {
		if algorithm == AlgorithmRX2 {
			return referenceVectors[i].rx2
		}
		return referenceVectors[i].rx0
	}
	run := func(name, algorithm, expect string) {
		t.Run(name, func(t *testing.T) {
			for i, vec := range referenceVectors {
				input := []byte(vec.input)
				if vec.hexInput {
					input, _ = hex.DecodeString(vec.input)
				}
				var got []byte
				var err error
				if algorithm == "" {
					got, err = v.HashWithContext(ctx, input, []byte(vec.key))
				} else {
					got, err = v.HashAlgorithmWithContext(ctx, algorithm, input, []byte(vec.key))
				}
				if err != nil {
					t.Fatalf("vector %d: %v", i, err)
				}
				if hex.EncodeToString(got) != want(i, expect) {
					t.Errorf("vector %d (%s): got %x, want %s", i, expect, got, want(i, expect))
				}
			}
		})
	}

	if info.Algorithm != AlgorithmRX0 && info.Algorithm != AlgorithmRX2 {
		t.Fatalf("daemon reports default algorithm %q; no reference vectors for it", info.Algorithm)
	}
	run("default", "", info.Algorithm)
	for _, alg := range info.Algorithms {
		if alg != AlgorithmRX0 && alg != AlgorithmRX2 {
			t.Errorf("daemon offers %q; no reference vectors for it", alg)
			continue
		}
		run(alg, alg, alg)
	}

	// The two test keys must both still be resident if the daemon has the
	// slots for them: hashing them again may not need another POST /seed.
	if info.SeedSlots >= 2 {
		after, err := v.InfoWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held := strings.Join(after.Seeds, ",")
		for _, key := range []string{"test key 000", "test key 001"} {
			if !strings.Contains(held, hex.EncodeToString([]byte(key))) {
				t.Errorf("daemon with %d seed slots no longer holds %q; it holds %q", after.SeedSlots, key, after.Seeds)
			}
		}
	}
}
