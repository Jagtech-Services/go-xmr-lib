package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// DaemonHTTPClient does not follow redirects: monerod never sends one, and a
// followed 307 would re-send the call to whatever host it names.
func TestDaemonHTTPClientDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var hits atomic.Int64
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, headerOK)
		}))
		src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Redirect(w, r, target.URL+r.URL.Path, status)
		}))
		_, err := NewClient(src.URL + "/json_rpc").GetLastBlockHeader(context.Background())
		src.Close()
		target.Close()
		var httpErr *HTTPError
		if hits.Load() != 0 || !errors.As(err, &httpErr) || httpErr.StatusCode != status {
			t.Errorf("%d: target hits %d, err %v; want no hits and an *HTTPError with the status", status, hits.Load(), err)
		}
	}
}
