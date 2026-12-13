package hashValidation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// seedPushDaemon counts the POST /seed requests it gets and hands each one,
// numbered from 1 and with its body read, to the test's handler, after
// reporting its arrival on entered. /hash always answers 403, like a daemon
// that has just restarted.
type seedPushDaemon struct {
	posts   atomic.Int64
	hashes  atomic.Int64
	entered chan struct{}
	srv     *httptest.Server
}

func newSeedPushDaemon(t *testing.T, handle func(n int64, w http.ResponseWriter, r *http.Request)) *seedPushDaemon {
	t.Helper()
	d := &seedPushDaemon{entered: make(chan struct{}, 64)}
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		// Reading the body to the end lets the server notice when the
		// client gives up, which ends r.Context().
		_, _ = io.Copy(io.Discard, r.Body)
		n := d.posts.Add(1)
		select {
		case d.entered <- struct{}{}:
		default:
		}
		handle(n, w, r)
	})
	mux.HandleFunc("/hash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		d.hashes.Add(1)
		w.WriteHeader(http.StatusForbidden)
	})
	d.srv = httptest.NewServer(mux)
	t.Cleanup(d.srv.Close)
	return d
}

// gate holds handlers until it is opened. It is opened at the latest when the
// test ends, before the server is closed, because closing the server waits
// for every handler.
type gate struct {
	ch   chan struct{}
	once sync.Once
}

func newGate(t *testing.T) *gate {
	g := &gate{ch: make(chan struct{})}
	t.Cleanup(g.open) // registered after the server's Close, so it runs first
	return g
}

func (g *gate) open() { g.once.Do(func() { close(g.ch) }) }

// countReseeds makes v report every reseed call on the returned channel once
// the call has noted which failed pushes it has already seen, just before it
// waits for its turn to push.
func countReseeds(v *RXVerifier) <-chan struct{} {
	queued := make(chan struct{}, 64)
	v.testHookReseedQueued = func() { queued <- struct{}{} }
	return queued
}

// receive returns the next value from ch, failing the test after ten
// seconds, so that a regression fails instead of hanging.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

// queueBehindFirstPush runs first in a goroutine and waits until its POST
// /seed has reached d. It then runs call in n more goroutines and waits until
// each of them is queued for a push of its own (queued has received n+1
// values: theirs and first's). It returns first's result and the results of
// the others, which arrive after the test lets the first push end.
func queueBehindFirstPush(t *testing.T, d *seedPushDaemon, queued <-chan struct{}, n int, first, call func() error) (firstErr, others <-chan error) {
	t.Helper()
	firstCh := make(chan error, 1)
	othersCh := make(chan error, n)
	go func() { firstCh <- first() }()
	receive(t, d.entered, "the first push to reach the daemon")
	for i := 0; i < n; i++ {
		go func() { othersCh <- call() }()
	}
	for i := 0; i < n+1; i++ {
		receive(t, queued, "every caller to queue for a push")
	}
	return firstCh, othersCh
}

// A push that failed used to be repeated by every caller queued behind it,
// one after another, each bounded only by SeedTimeout (2 minutes by default).
// The callers that waited for a push of their seed now return that push's
// error instead, so a daemon that fails gets one push per wave of callers.
func TestReseedFailureIsSharedWithQueuedCallers(t *testing.T) {
	const followers = 7
	seed := []byte("seed-A")

	t.Run("NewSeedWithContext, error status", func(t *testing.T) {
		g := newGate(t)
		d := newSeedPushDaemon(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
			select {
			case <-g.ch:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		v := NewRXVerifier(d.srv.URL)
		queued := countReseeds(v)
		push := func() error { return v.NewSeedWithContext(context.Background(), seed) }
		firstErr, others := queueBehindFirstPush(t, d, queued, followers, push, push)
		g.open()

		if err := receive(t, firstErr, "the first caller"); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("first caller: err = %v, want ErrInvalidResponse", err)
		}
		for i := 0; i < followers; i++ {
			if err := receive(t, others, "a queued caller"); !errors.Is(err, ErrInvalidResponse) {
				t.Errorf("queued caller: err = %v, want the failed push's ErrInvalidResponse", err)
			}
		}
		if got := d.posts.Load(); got != 1 {
			t.Fatalf("POST /seed sent %d times, want 1: the callers queued behind the failed push repeated it", got)
		}

		// The failure is not remembered for later callers: the next one
		// pushes again.
		if err := push(); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("caller after the failure: err = %v, want ErrInvalidResponse", err)
		}
		if got := d.posts.Load(); got != 2 {
			t.Fatalf("POST /seed sent %d times, want 2: a caller that arrived after the failure must push again", got)
		}
	})

	// The same for callers of Hash. After a daemon restart every /hash gets
	// 403 and heals with a forced push; those pushes share a failure too.
	t.Run("Hash healing a 403", func(t *testing.T) {
		g := newGate(t)
		d := newSeedPushDaemon(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
			select {
			case <-g.ch:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		v := NewRXVerifier(d.srv.URL)
		v.SetCurrentSeed(seed)
		queued := countReseeds(v)
		hash := func() error {
			h, err := v.Hash([]byte("input"), seed)
			if err == nil {
				return errors.New("Hash returned no error")
			}
			if h != nil {
				return errors.New("Hash returned a hash with its error")
			}
			return err
		}
		firstErr, others := queueBehindFirstPush(t, d, queued, followers, hash, hash)
		g.open()

		if err := receive(t, firstErr, "the first caller"); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("first caller: err = %v, want ErrInvalidResponse", err)
		}
		for i := 0; i < followers; i++ {
			if err := receive(t, others, "a queued caller"); !errors.Is(err, ErrInvalidResponse) {
				t.Errorf("queued caller: err = %v, want the failed push's ErrInvalidResponse", err)
			}
		}
		if got := d.posts.Load(); got != 1 {
			t.Fatalf("POST /seed sent %d times, want 1", got)
		}
		if got := d.hashes.Load(); got != followers+1 {
			t.Fatalf("POST /hash sent %d times, want %d: one per call, none retried after the failed push", got, followers+1)
		}
	})

	// A push that runs out of SeedTimeout failed because the daemon is too
	// slow, not because its caller gave up, so that failure is shared.
	t.Run("SeedTimeout", func(t *testing.T) {
		d := newSeedPushDaemon(t, func(_ int64, _ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done() // never answers
		})
		v := NewRXVerifier(d.srv.URL)
		v.SetSeedTimeout(50 * time.Millisecond)
		queued := countReseeds(v)
		// Hold the lock while every caller queues, so that SeedTimeout
		// cannot run out before they have.
		v.reseedLock <- struct{}{}
		errs := make(chan error, followers+1)
		for i := 0; i < followers+1; i++ {
			go func() { errs <- v.NewSeedWithContext(context.Background(), seed) }()
		}
		for i := 0; i < followers+1; i++ {
			receive(t, queued, "every caller to queue for a push")
		}
		<-v.reseedLock
		for i := 0; i < followers+1; i++ {
			if err := receive(t, errs, "a caller"); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want context.DeadlineExceeded", err)
			}
		}
		if got := d.posts.Load(); got != 1 {
			t.Fatalf("POST /seed sent %d times, want 1", got)
		}
	})
}

// deadlineContext is a context whose deadline passes when the test calls
// expire: its Err is then context.DeadlineExceeded.
type deadlineContext struct {
	context.Context
	done chan struct{}
	once sync.Once
	mu   sync.Mutex
	err  error
}

func newDeadlineContext() *deadlineContext {
	return &deadlineContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *deadlineContext) Done() <-chan struct{} { return c.done }

func (c *deadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *deadlineContext) expire() {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = context.DeadlineExceeded
		c.mu.Unlock()
		close(c.done)
	})
}

// The other side of sharing a failure: a push abandoned because its own
// caller's context ended says nothing about the daemon. The callers queued
// behind it must get the outcome of the next push, not the first caller's
// cancellation or deadline.
func TestReseedCancelledLeaderDoesNotPoisonWaiters(t *testing.T) {
	const followers = 7
	seed := []byte("seed-A")
	cases := []struct {
		name string
		// leader returns the first caller's context and the function that
		// ends it.
		leader     func() (context.Context, func())
		leaderErr  error
		next       int   // the status of every later POST /seed
		followErr  error // nil for success
		wantFollow string
	}{
		{"cancelled, the next push succeeds", func() (context.Context, func()) {
			return context.WithCancel(context.Background())
		}, context.Canceled, http.StatusNoContent, nil, "nil"},
		{"cancelled, the next push fails", func() (context.Context, func()) {
			return context.WithCancel(context.Background())
		}, context.Canceled, http.StatusInternalServerError, ErrInvalidResponse, "ErrInvalidResponse"},
		{"deadline passed, the next push fails", func() (context.Context, func()) {
			ctx := newDeadlineContext()
			return ctx, ctx.expire
		}, context.DeadlineExceeded, http.StatusInternalServerError, ErrInvalidResponse, "ErrInvalidResponse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate(t)
			d := newSeedPushDaemon(t, func(n int64, w http.ResponseWriter, r *http.Request) {
				if n == 1 { // the first caller's push, which it abandons
					select {
					case <-g.ch:
					case <-r.Context().Done():
					}
					return
				}
				w.WriteHeader(tc.next)
			})
			v := NewRXVerifier(d.srv.URL)
			queued := countReseeds(v)
			ctx, end := tc.leader()
			defer end()
			first := func() error { return v.NewSeedWithContext(ctx, seed) }
			follow := func() error { return v.NewSeedWithContext(context.Background(), seed) }
			firstErr, others := queueBehindFirstPush(t, d, queued, followers, first, follow)
			end()

			if err := receive(t, firstErr, "the first caller"); !errors.Is(err, tc.leaderErr) {
				t.Fatalf("first caller: err = %v, want %v", err, tc.leaderErr)
			}
			for i := 0; i < followers; i++ {
				err := receive(t, others, "a queued caller")
				if tc.followErr == nil && err != nil || tc.followErr != nil && !errors.Is(err, tc.followErr) || errors.Is(err, tc.leaderErr) {
					t.Errorf("queued caller: err = %v, want %s (the first caller ended with %v)", err, tc.wantFollow, tc.leaderErr)
				}
			}
			if got := d.posts.Load(); got != 2 {
				t.Fatalf("POST /seed sent %d times, want 2: the abandoned push and one for the queued callers", got)
			}
		})
	}
}

// What a queued caller may take from the failures recorded while it waited:
// only a failure of its own seed, recorded after it queued, and only until
// that seed is pushed successfully. The list keeps at most seedSlots+1 seeds.
func TestReseedFailureBookkeeping(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	a, b := []byte("seed-a"), []byte("seed-b")
	errA, errB := errors.New("push of a failed"), errors.New("push of b failed")

	queuedAt := v.failureCount()
	v.recordFailure(a, errA)
	if err := v.failureSince(a, queuedAt); !errors.Is(err, errA) {
		t.Fatalf("failure of a recorded after the caller queued: got %v, want %v", err, errA)
	}
	if err := v.failureSince(a, v.failureCount()); err != nil {
		t.Fatalf("failure of a recorded before the caller queued: got %v, want nil", err)
	}
	if err := v.failureSince(b, queuedAt); err != nil {
		t.Fatalf("seed b got the failure of seed a: %v", err)
	}

	// A later failure of the same seed replaces the earlier one.
	v.recordFailure(a, errB)
	if err := v.failureSince(a, queuedAt); !errors.Is(err, errB) {
		t.Fatalf("after a second failure of a: got %v, want %v", err, errB)
	}

	// A successful push of a clears it, even once a has left the
	// verifier's one-slot cache again.
	if err := v.NewSeedWithContext(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if err := v.NewSeedWithContext(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if _, held := v.seedState(a); held {
		t.Fatal("a is still in the one-slot cache")
	}
	if err := v.failureSince(a, queuedAt); err != nil {
		t.Fatalf("a failure of a outlived a successful push of a: %v", err)
	}

	// Bounded: with one seed slot, failures of two seeds are kept.
	before := v.failureCount()
	for _, s := range []string{"x", "y", "z"} {
		v.recordFailure([]byte(s), errors.New(s))
	}
	if n := len(v.failures); n != 2 {
		t.Fatalf("%d failures kept with one seed slot, want 2", n)
	}
	if err := v.failureSince([]byte("x"), before); err != nil {
		t.Fatalf("the oldest failure was kept beyond the bound: %v", err)
	}
	if err := v.failureSince([]byte("z"), before); err == nil || err.Error() != "z" {
		t.Fatalf("newest failure: got %v, want z", err)
	}
}
