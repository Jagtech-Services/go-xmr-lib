package hashValidation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// variantDaemon answers /hash with whatever variant report() returns in the
// RandomX-Algorithm header ("" sends none) and a hash derived from it, so a
// test can tell which answer a hash came from.
func variantDaemon(t *testing.T, report func(n int64) string) *httptest.Server {
	t.Helper()
	var n atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/hash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		alg := report(n.Add(1))
		if alg != "" {
			w.Header().Set("RandomX-Algorithm", alg)
		}
		_, _ = w.Write([]byte(variantHash(alg)))
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"randomx_service":"stub","algorithm":"rx/0","algorithms":["rx/0","rx/2"],"threads":1}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func variantHash(alg string) string {
	sum := sha256.Sum256([]byte("variant|" + alg))
	return hex.EncodeToString(sum[:])
}

// The default mode both pools use: no variant chosen. The first variant the
// daemon reports is remembered and any later change fails the call.
func TestDefaultModeRemembersReportedVariant(t *testing.T) {
	seed := []byte("seed")
	ctx := context.Background()

	t.Run("daemon switches variant", func(t *testing.T) {
		var current atomic.Value
		current.Store(AlgorithmRX0)
		v := NewRXVerifier(variantDaemon(t, func(int64) string { return current.Load().(string) }).URL)
		if h, err := v.HashWithContext(ctx, []byte("in"), seed); err != nil || hex.EncodeToString(h) != variantHash(AlgorithmRX0) {
			t.Fatalf("first hash = %x, %v", h, err)
		}
		if got := v.ObservedAlgorithm(); got != AlgorithmRX0 {
			t.Fatalf("ObservedAlgorithm = %q, want rx/0", got)
		}
		current.Store("RX/0") // same variant, other case
		if _, err := v.HashWithContext(ctx, []byte("in"), seed); err != nil {
			t.Fatalf("same variant in another case: %v", err)
		}
		current.Store(AlgorithmRX2) // the daemon was restarted with -algo rx/2
		h, err := v.Hash([]byte("in"), seed)
		if !errors.Is(err, ErrAlgorithmMismatch) || h != nil {
			t.Fatalf("after the switch: hash %x err %v, want no hash and ErrAlgorithmMismatch", h, err)
		}
		if got := v.ObservedAlgorithm(); got != AlgorithmRX0 {
			t.Fatalf("ObservedAlgorithm after a mismatch = %q, want rx/0 kept", got)
		}
		if err := v.CheckAlgorithm(ctx, AlgorithmRX0); err != nil {
			t.Fatalf("CheckAlgorithm(rx/0) = %v", err)
		}
		// Requests that name a variant neither check nor change it.
		if _, err := v.HashAlgorithmWithContext(ctx, AlgorithmRX2, []byte("in"), seed); err != nil {
			t.Fatalf("explicit rx/2: %v", err)
		}
		if got := v.ObservedAlgorithm(); got != AlgorithmRX0 {
			t.Fatalf("ObservedAlgorithm after an explicit request = %q", got)
		}
		// SetAlgorithm forgets it; the next answer is remembered afresh.
		if err := v.SetAlgorithm(""); err != nil {
			t.Fatal(err)
		}
		if got := v.ObservedAlgorithm(); got != "" {
			t.Fatalf("ObservedAlgorithm after SetAlgorithm = %q, want empty", got)
		}
		if h, err := v.HashWithContext(ctx, []byte("in"), seed); err != nil || hex.EncodeToString(h) != variantHash(AlgorithmRX2) {
			t.Fatalf("after SetAlgorithm: hash %x err %v", h, err)
		}
		if got := v.ObservedAlgorithm(); got != AlgorithmRX2 {
			t.Fatalf("ObservedAlgorithm = %q, want rx/2", got)
		}
		if err := v.CheckAlgorithm(ctx, AlgorithmRX0); !errors.Is(err, ErrAlgorithmMismatch) {
			t.Fatalf("CheckAlgorithm(rx/0) with rx/2 observed = %v, want ErrAlgorithmMismatch", err)
		}
	})

	// Every randomx-service that sends no RandomX-Algorithm header computes
	// rx/0 only, so an answer without it stands for rx/0.
	for _, tc := range []struct {
		name          string
		before, after string // the header of the first answer and of the rest
		wantErr       bool
		wantObserved  string
	}{
		// randomx-service rolled back from the fork to a build without the
		// header: the variant did not change.
		{"rollback from rx/0 to no header", AlgorithmRX0, "", false, AlgorithmRX0},
		{"rollback from rx/2 to no header", AlgorithmRX2, "", true, AlgorithmRX2},
		// upstream randomx-service replaced by the fork.
		{"upgrade from no header to rx/0", "", AlgorithmRX0, false, AlgorithmRX0},
		{"upgrade from no header to RX/0", "", "RX/0", false, AlgorithmRX0},
		{"upgrade from no header to rx/2", "", AlgorithmRX2, true, AlgorithmRX0},
		{"never a header", "", "", false, AlgorithmRX0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := NewRXVerifier(variantDaemon(t, func(n int64) string {
				if n == 1 {
					return tc.before
				}
				return tc.after
			}).URL)
			if _, err := v.HashWithContext(ctx, []byte("in"), seed); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				h, err := v.HashWithContext(ctx, []byte("in"), seed)
				if tc.wantErr {
					if !errors.Is(err, ErrAlgorithmMismatch) || h != nil {
						t.Fatalf("hash %d: %x %v, want no hash and ErrAlgorithmMismatch", i, h, err)
					}
				} else if err != nil || hex.EncodeToString(h) != variantHash(tc.after) {
					t.Fatalf("hash %d: %x %v, want the daemon's hash", i, h, err)
				}
			}
			if got := v.ObservedAlgorithm(); got != tc.wantObserved {
				t.Fatalf("ObservedAlgorithm = %q, want %q", got, tc.wantObserved)
			}
			err := v.CheckAlgorithm(ctx, AlgorithmRX0) // the stub's /info defaults to rx/0
			if wantCheck := tc.wantObserved == AlgorithmRX0; (err == nil) != wantCheck {
				t.Fatalf("CheckAlgorithm(rx/0) = %v", err)
			}
		})
	}
}

// A pool in default mode (no SetAlgorithm, as both pools run) keeps
// validating when randomx-service is rolled back from the fork to a build
// without the RandomX-Algorithm header: such a build computes rx/0, the
// variant remembered, so no hash fails and nothing has to be reset.
func TestDefaultModeSurvivesRollbackToDaemonWithoutHeader(t *testing.T) {
	var header atomic.Value
	header.Store(AlgorithmRX0) // the fork with its default -algo
	v := NewRXVerifier(variantDaemon(t, func(int64) string { return header.Load().(string) }).URL)
	seed := []byte("seed")
	if _, err := v.Hash([]byte("in"), seed); err != nil {
		t.Fatal(err)
	}
	header.Store("") // rolled back
	var wg sync.WaitGroup
	var fails atomic.Int64
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h, err := v.Hash([]byte("in"), seed); err != nil || hex.EncodeToString(h) != variantHash("") {
				fails.Add(1)
				t.Errorf("after the rollback: %x %v", h, err)
			}
		}()
	}
	wg.Wait()
	if fails.Load() != 0 {
		t.Fatalf("%d/32 hashes failed after the rollback", fails.Load())
	}
	if got := v.ObservedAlgorithm(); got != AlgorithmRX0 {
		t.Fatalf("ObservedAlgorithm = %q, want rx/0", got)
	}
	// Rolling forward to a fork whose default is rx/2 is a change.
	header.Store(AlgorithmRX2)
	if _, err := v.Hash([]byte("in"), seed); !errors.Is(err, ErrAlgorithmMismatch) {
		t.Fatalf("after a switch to rx/2: %v, want ErrAlgorithmMismatch", err)
	}
}

// Concurrent first answers that disagree: exactly one variant is remembered,
// every hash returned came from an answer reporting it, and every other call
// failed with ErrAlgorithmMismatch. Run with -race.
func TestDefaultModeConcurrentFirstAnswers(t *testing.T) {
	const calls = 64
	var rx0, rx2 atomic.Int64
	start := make(chan struct{})
	srv := variantDaemon(t, func(n int64) string {
		if n%2 == 0 {
			rx2.Add(1)
			return AlgorithmRX2
		}
		rx0.Add(1)
		return AlgorithmRX0
	})
	v := NewRXVerifier(srv.URL)
	v.SetCurrentSeed([]byte("seed"))

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		hashes    = map[string]int{}
		mismatch  int
		otherErrs []error
	)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h, err := v.HashWithContext(context.Background(), []byte("in"), []byte("seed"))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				hashes[hex.EncodeToString(h)]++
			case errors.Is(err, ErrAlgorithmMismatch):
				mismatch++
			default:
				otherErrs = append(otherErrs, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(otherErrs) > 0 {
		t.Fatalf("unexpected errors: %v", otherErrs)
	}
	seen := v.ObservedAlgorithm()
	if seen != AlgorithmRX0 && seen != AlgorithmRX2 {
		t.Fatalf("ObservedAlgorithm = %q", seen)
	}
	if len(hashes) != 1 || hashes[variantHash(seen)] == 0 {
		t.Fatalf("returned hashes %v, want only the %s hash", hashes, seen)
	}
	wantOK := rx0.Load()
	if seen == AlgorithmRX2 {
		wantOK = rx2.Load()
	}
	if int64(hashes[variantHash(seen)]) != wantOK || int64(mismatch) != calls-wantOK {
		t.Fatalf("%d hashes and %d mismatches; the daemon answered %d with %s (rx/0 %d, rx/2 %d)",
			hashes[variantHash(seen)], mismatch, wantOK, seen, rx0.Load(), rx2.Load())
	}
	t.Logf("remembered %s: %d hashes, %d mismatches", seen, hashes[variantHash(seen)], mismatch)
}

// Concurrent first answers that agree all succeed.
func TestDefaultModeConcurrentAgreeingAnswers(t *testing.T) {
	v := NewRXVerifier(variantDaemon(t, func(int64) string { return AlgorithmRX0 }).URL)
	v.SetCurrentSeed([]byte("seed"))
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.HashWithContext(context.Background(), []byte("in"), []byte("seed")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := v.ObservedAlgorithm(); got != AlgorithmRX0 {
		t.Fatalf("ObservedAlgorithm = %q", got)
	}
}
