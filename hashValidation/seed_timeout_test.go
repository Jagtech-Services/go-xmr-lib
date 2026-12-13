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

// newSlowSeedDaemon answers /seed after seedDelay, the way randomx-service
// does while it builds a dataset, and /hash and /info at once.
func newSlowSeedDaemon(t *testing.T, seedDelay time.Duration) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var seedPosts atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		seedPosts.Add(1)
		select {
		case <-time.After(seedDelay):
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/hash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(stubHashHex))
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"randomx_service":"stub","algorithm":"rx/0","threads":1}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &seedPosts
}

func TestSeedTimeoutDefaults(t *testing.T) {
	if DefaultRXVerifierSeedTimeout != 2*time.Minute {
		t.Fatalf("DefaultRXVerifierSeedTimeout = %v, want 2m", DefaultRXVerifierSeedTimeout)
	}
	if got := NewRXVerifier("").SeedTimeout(); got != DefaultRXVerifierSeedTimeout {
		t.Fatalf("NewRXVerifier: SeedTimeout = %v, want %v", got, DefaultRXVerifierSeedTimeout)
	}
	// A short client timeout does not shorten /seed...
	if got := NewRXVerifierWithTimeout("", time.Second).SeedTimeout(); got != DefaultRXVerifierSeedTimeout {
		t.Fatalf("NewRXVerifierWithTimeout(1s): SeedTimeout = %v, want %v", got, DefaultRXVerifierSeedTimeout)
	}
	// ...and a longer one is never cut down for it.
	if got := NewRXVerifierWithTransport("", 5*time.Minute, nil).SeedTimeout(); got != 5*time.Minute {
		t.Fatalf("NewRXVerifierWithTransport(5m): SeedTimeout = %v, want 5m", got)
	}
	v := NewRXVerifier("")
	v.SetSeedTimeout(time.Second)
	if got := v.SeedTimeout(); got != time.Second {
		t.Fatalf("after SetSeedTimeout(1s): %v", got)
	}
	for _, d := range []time.Duration{0, -time.Second} {
		v.SetSeedTimeout(d)
		if got := v.SeedTimeout(); got != DefaultRXVerifierSeedTimeout {
			t.Fatalf("after SetSeedTimeout(%v): %v, want the default", d, got)
		}
	}
	// /hash and /info keep the constructor's timeout exactly.
	if v := NewRXVerifierWithTimeout("", 3*time.Second); v.httpSession.Timeout != 3*time.Second {
		t.Fatalf("client Timeout = %v, want 3s", v.httpSession.Timeout)
	}
}

// A /seed that takes longer than the /hash timeout (a dataset build) still
// succeeds, through every path that pushes a seed, while /hash stays bounded
// by the constructor's timeout.
func TestSlowSeedOutlivesHashTimeout(t *testing.T) {
	const hashTimeout = 200 * time.Millisecond
	const seedDelay = 4 * hashTimeout
	srv, seedPosts := newSlowSeedDaemon(t, seedDelay)

	v := NewRXVerifierWithTimeout(srv.URL, hashTimeout)
	if err := v.NewSeed([]byte("slow-1")); err != nil {
		t.Fatalf("NewSeed: %v", err)
	}
	if err := v.NewSeedWithContext(context.Background(), []byte("slow-2")); err != nil {
		t.Fatalf("NewSeedWithContext: %v", err)
	}
	if err := v.ForceSeedWithContext(context.Background(), []byte("slow-2")); err != nil {
		t.Fatalf("ForceSeedWithContext: %v", err)
	}
	// Hash pushes an unknown seed first.
	if _, err := v.Hash([]byte("in"), []byte("slow-3")); err != nil {
		t.Fatalf("Hash with a new seed: %v", err)
	}
	if got := seedPosts.Load(); got != 4 {
		t.Fatalf("POST /seed count = %d, want 4", got)
	}

	hanging := newHangingDaemon(t, 30*time.Second)
	hv := NewRXVerifierWithTimeout(hanging.URL, hashTimeout)
	hv.SetCurrentSeed([]byte("s"))
	start := time.Now()
	if _, err := hv.Hash([]byte("in"), []byte("s")); !isTimeoutShaped(err) {
		t.Fatalf("Hash against a hanging /hash: err = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Hash took %v with a %v timeout", elapsed, hashTimeout)
	}
}

// SetSeedTimeout bounds /seed, and a caller's context that ends sooner still
// wins.
func TestSeedTimeoutBoundsSlowSeed(t *testing.T) {
	srv, _ := newSlowSeedDaemon(t, 30*time.Second)

	v := NewRXVerifier(srv.URL)
	v.SetSeedTimeout(150 * time.Millisecond)
	start := time.Now()
	err := v.NewSeed([]byte("never"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("NewSeed: err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("NewSeed took %v with a 150ms seed timeout", elapsed)
	}
	if v.CurrentSeed() != nil {
		t.Fatal("a timed-out /seed was recorded as pushed")
	}

	v = NewRXVerifier(srv.URL) // seed timeout: two minutes
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start = time.Now()
	if err := v.NewSeedWithContext(ctx, []byte("never")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("NewSeedWithContext: err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("NewSeedWithContext took %v to honour a 150ms context", elapsed)
	}
}

// SetSeedTimeout may race with pushes; run with -race.
func TestSetSeedTimeoutIsConcurrencySafe(t *testing.T) {
	srv, _ := newSlowSeedDaemon(t, time.Millisecond)
	v := NewRXVerifier(srv.URL)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			v.SetSeedTimeout(time.Duration(i+1) * time.Second)
			_ = v.SeedTimeout()
		}(i)
		go func(i int) {
			defer wg.Done()
			if err := v.ForceSeedWithContext(context.Background(), []byte{byte(i) + 1}); err != nil {
				t.Errorf("ForceSeedWithContext: %v", err)
			}
		}(i)
	}
	wg.Wait()
}
