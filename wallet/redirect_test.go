package wallet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// redirectPair returns a server that answers every request with status and a
// Location naming target, and a target that would happily answer a transfer.
// The counter records how many requests reached the target.
func redirectPair(t *testing.T, status int) (from string, hits *atomic.Int64) {
	t.Helper()
	hits = new(atomic.Int64)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"`+txHashA+`","in":[]}}`)
	}))
	t.Cleanup(target.Close)
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, target.URL+r.URL.Path, status)
	}))
	t.Cleanup(src.Close)
	return src.URL + "/json_rpc", hits
}

var redirectStatuses = []int{
	http.StatusMovedPermanently,
	http.StatusFound,
	http.StatusTemporaryRedirect,
	http.StatusPermanentRedirect,
}

// A redirect is never followed for a transfer: not with WalletHTTPClient and
// not with a caller's client that would follow it. The 3xx is ambiguous, and
// the caller's client is left as it was.
func TestSendXMR_DoesNotFollowRedirects(t *testing.T) {
	for _, status := range redirectStatuses {
		for _, name := range []string{"WalletHTTPClient", "caller client"} {
			url, hits := redirectPair(t, status)
			c := NewClient(url)
			var callers *http.Client
			if name == "caller client" {
				callers = &http.Client{Timeout: 5 * time.Second} // Go's default redirect policy
				c.HTTPClient = callers
			}
			receipt, err := c.SendXMR(context.Background(), oneTransfer)
			if hits.Load() != 0 {
				t.Errorf("%d via %s: the redirect target received %d request(s)", status, name, hits.Load())
			}
			if err == nil || receipt.Result.TxHash != "" {
				t.Errorf("%d via %s: tx_hash %q err %v, want an error", status, name, receipt.Result.TxHash, err)
				continue
			}
			if !errors.Is(err, ErrAmbiguousBroadcast) {
				t.Errorf("%d via %s: err = %v, want ErrAmbiguousBroadcast", status, name, err)
			}
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
				t.Errorf("%d via %s: err = %v, want an *HTTPError with the status", status, name, err)
			}
			if callers != nil && callers.CheckRedirect != nil {
				t.Errorf("%d via %s: SendXMR changed the caller's client", status, name)
			}
		}
	}
}

// WalletHTTPClient refuses redirects for every call, not only transfers.
func TestWalletHTTPClientDoesNotFollowRedirects(t *testing.T) {
	for _, status := range redirectStatuses {
		url, hits := redirectPair(t, status)
		_, err := NewClient(url).GetTransfers(context.Background(), GetTransfersParams{In: true})
		var httpErr *HTTPError
		if hits.Load() != 0 || !errors.As(err, &httpErr) || httpErr.StatusCode != status {
			t.Errorf("%d: target hits %d, err %v; want no hits and an *HTTPError with the status", status, hits.Load(), err)
		}
	}
}
