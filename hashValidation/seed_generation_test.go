package hashValidation

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// Ported from the RXv2 readiness review (HV-6): SetCurrentSeed used to store
// generation 0 for a seed the verifier had pushed itself. A goroutine that
// had seen the seed at generation N, got a 422 and asked for a forced push
// then saw 0 != N, assumed another goroutine had already pushed, skipped the
// push and failed with ErrBadSeed although one push would have healed it.
func TestReviewSetCurrentSeedDefeatsForcedReseed(t *testing.T) {
	seed := []byte("seed-A")
	var (
		mu        sync.Mutex
		held      bool
		seedPosts atomic.Int64
		hashCalls atomic.Int64
		v         *RXVerifier
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		seedPosts.Add(1)
		mu.Lock()
		held = true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/hash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := hashCalls.Add(1)
		mu.Lock()
		if n == 2 {
			// Another client evicted the seed from the daemon...
			held = false
			// ...and, concurrently, the application re-declares the seed
			// it already uses (the documented use of SetCurrentSeed).
			v.SetCurrentSeed(seed)
		}
		h := held
		mu.Unlock()
		if !h {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		_, _ = w.Write([]byte(stubHashHex))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	v = NewRXVerifier(srv.URL)

	if _, err := v.HashWithContext(context.Background(), []byte("in"), seed); err != nil {
		t.Fatalf("first hash: %v", err)
	}
	if _, err := v.HashWithContext(context.Background(), []byte("in"), seed); err != nil {
		t.Fatalf("second hash failed with %v although one forced push heals it (POST /seed %d, /hash %d)",
			err, seedPosts.Load(), hashCalls.Load())
	}
	if got := seedPosts.Load(); got != 2 {
		t.Fatalf("POST /seed sent %d times, want 2 (first use, then the heal)", got)
	}
}

// Ported from the review (HV-6): a forced push that raced with
// SetCurrentSeed for the same seed was skipped, so ForceSeedWithContext could
// return nil without sending anything.
func TestReviewForceSeedSkippedAfterSetCurrentSeed(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	seed := []byte("seed-A")
	if err := v.NewSeedWithContext(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	since := v.pushCount() // what ForceSeedWithContext observes first
	v.SetCurrentSeed(seed) // concurrent re-declaration
	before := d.seedPosts.Load()
	if err := v.reseed(context.Background(), seed, true, since); err != nil {
		t.Fatal(err)
	}
	if d.seedPosts.Load() == before {
		t.Fatalf("forced reseed was skipped (since=%d); no POST /seed was sent", since)
	}
}

// SetCurrentSeed keeps the generation of a seed the verifier pushed itself,
// and a seed it was only told about stays at generation 0.
func TestSetCurrentSeedKeepsGeneration(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	v.SetSeedSlots(3)
	for _, s := range []string{"a", "b"} {
		if err := v.NewSeedWithContext(context.Background(), []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	genB, _ := v.seedState([]byte("b"))
	if genB != 2 {
		t.Fatalf("gen(b) = %d, want 2", genB)
	}
	v.SetCurrentSeed([]byte("b"))
	if gen, ok := v.seedState([]byte("b")); !ok || gen != genB {
		t.Fatalf("after SetCurrentSeed(b): gen %d ok %v, want %d", gen, ok, genB)
	}
	if _, ok := v.seedState([]byte("a")); ok {
		t.Fatal("SetCurrentSeed kept a seed other than its input")
	}
	v.SetCurrentSeed([]byte("c"))
	if gen, ok := v.seedState([]byte("c")); !ok || gen != 0 {
		t.Fatalf("declared-only seed: gen %d ok %v, want 0", gen, ok)
	}
}

// A forced push is skipped only when the seed was pushed after the request
// that failed was sent: a push from before it, or a declaration, does not
// count.
func TestForcedReseedSkipRule(t *testing.T) {
	d := newFakeDaemon(t)
	v := NewRXVerifier(d.srv.URL)
	seed := []byte("seed")
	if err := v.NewSeedWithContext(context.Background(), seed); err != nil { // gen 1
		t.Fatal(err)
	}

	// Pushed before the failed request (gen 1, sent at count 1): push.
	before := d.seedPosts.Load()
	if err := v.reseed(context.Background(), seed, true, 1); err != nil {
		t.Fatal(err)
	}
	if d.seedPosts.Load() != before+1 {
		t.Fatal("a push from before the failed request suppressed the forced push")
	}

	// Pushed after the failed request was sent (gen 2, sent at count 1): skip.
	before = d.seedPosts.Load()
	if err := v.reseed(context.Background(), seed, true, 1); err != nil {
		t.Fatal(err)
	}
	if d.seedPosts.Load() != before {
		t.Fatal("a push made after the failed request was sent was repeated")
	}

	// Declared only (gen 0), forced at count 0: push.
	w := NewRXVerifier(d.srv.URL)
	w.SetCurrentSeed(seed)
	before = d.seedPosts.Load()
	if err := w.ForceSeedWithContext(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	if d.seedPosts.Load() != before+1 {
		t.Fatal("generation 0 counted as a push")
	}
}
