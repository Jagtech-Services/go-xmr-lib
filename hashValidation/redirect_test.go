package hashValidation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The verifier never follows a redirect: a followed 307 would send the input
// and its RandomX-Seed and RandomX-Algorithm headers to another host and take
// that host's answer as the hash. The 3xx is an ErrInvalidResponse instead.
func TestRXVerifierDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var hits atomic.Int64
		other := newStubDaemon(t)
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect) // never reached
		}))
		src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Redirect(w, r, target.URL+r.URL.Path, status)
		}))

		v := NewRXVerifier(src.URL)
		check := func(op string, err error) {
			t.Helper()
			var se *StatusError
			if !errors.Is(err, ErrInvalidResponse) || !errors.As(err, &se) || se.StatusCode != status || se.Op != op {
				t.Errorf("%d /%s: err = %v, want a *StatusError for /%s with the status, wrapping ErrInvalidResponse", status, op, err, op)
			}
		}
		_, err := v.HashWithContext(context.Background(), []byte("in"), []byte("seed")) // pushes the seed first
		check("seed", err)
		v.SetCurrentSeed([]byte("seed"))
		_, err = v.HashAlgorithmWithContext(context.Background(), AlgorithmRX2, []byte("in"), []byte("seed"))
		check("hash", err)
		_, err = v.InfoWithContext(context.Background())
		check("info", err)
		if hits.Load() != 0 {
			t.Errorf("%d: the redirect target received %d request(s)", status, hits.Load())
		}
		src.Close()
		target.Close()
	}
}
