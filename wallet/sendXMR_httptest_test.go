package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// withMoneroWalletEnv points MONERO_WALLET at url for the duration of the test and
// restores the previous value afterward.
func withMoneroWalletEnv(t *testing.T, url string) {
	t.Helper()
	prev, had := os.LookupEnv("MONERO_WALLET")
	if err := os.Setenv("MONERO_WALLET", url); err != nil {
		t.Fatalf("failed to set MONERO_WALLET: %v", err)
	}
	t.Cleanup(func() {
		if had {
			os.Setenv("MONERO_WALLET", prev)
		} else {
			os.Unsetenv("MONERO_WALLET")
		}
	})
}

// TestSendXMR_MockServerSuccess covers a mock server returning a valid 200 JSON-RPC
// transfer response, asserting fields decode correctly and that PaymentID round-trips
// through the request body the mock server observes.
func TestSendXMR_MockServerSuccess(t *testing.T) {
	var observedBody xmrWalletTransferShell

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("mock server: failed to read request body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := json.Unmarshal(body, &observedBody); err != nil {
			t.Errorf("mock server: failed to unmarshal request body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"id": "0",
			"jsonrpc": "2.0",
			"result": {
				"amount": 100000000000,
				"fee": 86897600000,
				"multisig_txset": "",
				"tx_blob": "",
				"tx_hash": "7663438de4f72b25a0e395b770ea9ecf7108cd2f0c4b75be0b14a103d3362be9",
				"tx_key": "somekey",
				"tx_metadata": "",
				"unsigned_txset": ""
			}
		}`))
	}))
	defer server.Close()

	withMoneroWalletEnv(t, server.URL)

	paymentID := "0123456789abcdef"
	receipt, err := SendXMR(context.Background(), XMRWalletTransfer{
		Destinations: []XMRPayment{
			{Amount: 100000000000, Address: "someaddress"},
		},
		Priority:  1,
		RingSize:  16,
		GetTxKey:  true,
		PaymentID: &paymentID,
	})
	if err != nil {
		t.Fatalf("SendXMR() unexpected error: %v", err)
	}
	if receipt.Result.TxHash != "7663438de4f72b25a0e395b770ea9ecf7108cd2f0c4b75be0b14a103d3362be9" {
		t.Errorf("unexpected TxHash: %v", receipt.Result.TxHash)
	}
	if receipt.Result.Amount != 100000000000 {
		t.Errorf("unexpected Amount: %v", receipt.Result.Amount)
	}
	if receipt.Result.Fee != 86897600000 {
		t.Errorf("unexpected Fee: %v", receipt.Result.Fee)
	}

	if observedBody.Params.PaymentID == nil || *observedBody.Params.PaymentID != paymentID {
		t.Errorf("PaymentID did not round-trip through the request body observed by the mock server: got %v, want %v", observedBody.Params.PaymentID, paymentID)
	}
}

// TestSendXMR_ContextTimeoutIsAmbiguous covers SendXMR's context/timeout behavior: a
// mock server that sleeps past a short context deadline must return an error that is
// errors.Is(err, context.DeadlineExceeded) AND errors.Is(err, ErrAmbiguousBroadcast),
// because we can't tell whether the wallet processed the transfer before we gave up
// waiting on the response.
func TestSendXMR_ContextTimeoutIsAmbiguous(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"0","jsonrpc":"2.0","result":{}}`))
	}))
	defer server.Close()

	withMoneroWalletEnv(t, server.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	_, err := SendXMR(ctx, XMRWalletTransfer{
		Destinations: []XMRPayment{{Amount: 100, Address: "someaddress"}},
		Priority:     1,
		RingSize:     16,
	})
	if err == nil {
		t.Fatal("SendXMR() expected an error due to context timeout, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("SendXMR() error = %v, want errors.Is(err, context.DeadlineExceeded) to be true", err)
	}
	if !errors.Is(err, ErrAmbiguousBroadcast) {
		t.Errorf("SendXMR() error = %v, want errors.Is(err, ErrAmbiguousBroadcast) to be true", err)
	}
}

// TestSendXMR_NonSuccessStatus covers a mock server returning a non-2xx status. Every
// status must produce a distinct status-code error carrying a snippet of the body.
// Only statuses that mean the request was refused before wallet-rpc's handler ran
// are definitive. Everything else is ErrAmbiguousBroadcast: a gateway that timed out
// on a wallet which went on to relay answers 502/504, Envoy answers 408 once a
// forwarded request's upstream stays silent too long, and a status this library does
// not know cannot be trusted either.
func TestSendXMR_NonSuccessStatus(t *testing.T) {
	for status, wantAmbiguous := range map[int]bool{
		http.StatusBadRequest:                  false,
		http.StatusUnauthorized:                false,
		http.StatusForbidden:                   false,
		http.StatusNotFound:                    false,
		http.StatusMethodNotAllowed:            false,
		http.StatusProxyAuthRequired:           false,
		http.StatusLengthRequired:              false,
		http.StatusRequestEntityTooLarge:       false,
		http.StatusRequestURITooLong:           false,
		http.StatusRequestHeaderFieldsTooLarge: false,

		http.StatusMultipleChoices:      true,
		http.StatusMovedPermanently:     true,
		http.StatusFound:                true,
		http.StatusSeeOther:             true,
		http.StatusTemporaryRedirect:    true,
		http.StatusPermanentRedirect:    true,
		http.StatusPaymentRequired:      true,
		http.StatusNotAcceptable:        true,
		http.StatusRequestTimeout:       true,
		http.StatusConflict:             true,
		http.StatusGone:                 true,
		http.StatusUnsupportedMediaType: true,
		http.StatusTeapot:               true,
		http.StatusMisdirectedRequest:   true,
		http.StatusTooEarly:             true,
		http.StatusTooManyRequests:      true,
		499:                             true, // nginx: client closed request
		http.StatusInternalServerError:  true,
		http.StatusNotImplemented:       true,
		http.StatusBadGateway:           true,
		http.StatusServiceUnavailable:   true,
		http.StatusGatewayTimeout:       true,
		599:                             true,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("wallet is locked"))
		}))
		withMoneroWalletEnv(t, server.URL)

		_, err := SendXMR(context.Background(), XMRWalletTransfer{
			Destinations: []XMRPayment{{Amount: 100, Address: "someaddress"}},
			Priority:     1,
			RingSize:     16,
		})
		server.Close()
		if err == nil {
			t.Fatalf("HTTP %d: expected an error, got nil", status)
		}
		if got := errors.Is(err, ErrAmbiguousBroadcast); got != wantAmbiguous {
			t.Errorf("HTTP %d: ambiguous = %v, want %v (err = %v)", status, got, wantAmbiguous, err)
		}
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
			t.Errorf("HTTP %d: err = %v, want an *HTTPError carrying the status", status, err)
		}
		if !strings.Contains(err.Error(), strconv.Itoa(status)) || !strings.Contains(err.Error(), "wallet is locked") {
			t.Errorf("HTTP %d: err = %v, want the status code and a snippet of the body", status, err)
		}
	}
}

// TestSendXMR_ConnectionResetIsAmbiguous covers the "connection reset mid-response"
// class of ambiguous failure: the server accepts the connection, then hangs up abruptly
// without ever writing a response. This must be classified as ErrAmbiguousBroadcast.
func TestSendXMR_ConnectionResetIsAmbiguous(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// Accept the connection (and thus the request) then hang up without
			// writing anything back, simulating a mid-flight connection reset.
			conn.Close()
		}
	}()

	withMoneroWalletEnv(t, "http://"+ln.Addr().String())

	_, err = SendXMR(context.Background(), XMRWalletTransfer{
		Destinations: []XMRPayment{{Amount: 100, Address: "someaddress"}},
		Priority:     1,
		RingSize:     16,
	})
	if err == nil {
		t.Fatal("SendXMR() expected an error due to connection reset, got nil")
	}
	if !errors.Is(err, ErrAmbiguousBroadcast) {
		t.Errorf("SendXMR() error = %v, want errors.Is(err, ErrAmbiguousBroadcast) to be true", err)
	}
}

// closeTrackingBody wraps an io.ReadCloser and records whether Close was called on it,
// so tests can assert that response bodies are actually closed by SendXMR.
type closeTrackingBody struct {
	io.ReadCloser
	closed *bool
}

func (c *closeTrackingBody) Close() error {
	*c.closed = true
	return c.ReadCloser.Close()
}

// closeTrackingTransport wraps http.DefaultTransport, replacing every response body
// with a closeTrackingBody so the test can observe whether it was closed.
type closeTrackingTransport struct {
	closed *bool
}

func (t *closeTrackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	resp.Body = &closeTrackingBody{ReadCloser: resp.Body, closed: t.closed}
	return resp, nil
}

// TestSendXMR_ClosesResponseBody asserts that SendXMR closes the HTTP response body it
// received, so successful RPC calls don't leak connections/file descriptors. This is a
// black-box way to test resp.Body.Close() behavior via a custom http.RoundTripper that
// wraps the body and records whether Close() was invoked.
func TestSendXMR_ClosesResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"` + txHashA + `"}}`))
	}))
	defer server.Close()

	withMoneroWalletEnv(t, server.URL)

	closed := false
	prevClient := WalletHTTPClient
	WalletHTTPClient = &http.Client{
		Timeout:   prevClient.Timeout,
		Transport: &closeTrackingTransport{closed: &closed},
	}
	t.Cleanup(func() { WalletHTTPClient = prevClient })

	if _, err := SendXMR(context.Background(), XMRWalletTransfer{
		Destinations: []XMRPayment{{Amount: 100, Address: "someaddress"}},
		Priority:     1,
		RingSize:     16,
	}); err != nil {
		t.Fatalf("SendXMR() unexpected error: %v", err)
	}
	if !closed {
		t.Error("SendXMR() did not close the HTTP response body")
	}
}

// The definitive statuses are exactly the ones TestSendXMR_NonSuccessStatus
// expects to be definitive; anything added to the allowlist needs a reason
// in errors.go and a line in that table.
func TestTransferRefusedStatusesAreExactlyTheRefusals(t *testing.T) {
	want := []int{400, 401, 403, 404, 405, 407, 411, 413, 414, 431}
	if len(transferRefusedStatuses) != len(want) {
		t.Fatalf("transferRefusedStatuses has %d entries, want %d (%v)", len(transferRefusedStatuses), len(want), want)
	}
	for _, status := range want {
		if !transferRefusedStatuses[status] {
			t.Errorf("status %d missing from transferRefusedStatuses", status)
		}
	}
}

// SendXMR's definitive outcomes are only sound if a transfer request that may
// have reached the wallet is never sent again (see SendXMR). This pins the
// part of that the library controls: neither SendXMR nor the default
// client's transport resends a transfer whose request was delivered, even on
// a reused keep-alive connection, where net/http does retry requests it
// considers replayable (such as one carrying an Idempotency-Key header).
func TestSendXMR_DeliveredTransferIsNeverResent(t *testing.T) {
	var transfers, conns atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method != "transfer" {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"0","result":{}}`)
			return
		}
		// The wallet got the whole request (and may be relaying it); the
		// connection drops before it answers.
		transfers.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	c := NewClient(srv.URL) // WalletHTTPClient, as consumers use by default
	reused := false
	for attempt := 0; attempt < 20 && !reused; attempt++ {
		// A call that leaves an idle keep-alive connection behind.
		if _, err := c.GetTransfers(context.Background(), GetTransfersParams{Out: true}); err != nil {
			t.Fatal(err)
		}
		var gotConn []bool
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { gotConn = append(gotConn, info.Reused) },
		})
		before := transfers.Load()
		_, err := c.SendXMR(ctx, XMRWalletTransfer{Destinations: []XMRPayment{{Amount: 1, Address: "a"}}})
		if !errors.Is(err, ErrAmbiguousBroadcast) {
			t.Fatalf("attempt %d: err = %v, want ErrAmbiguousBroadcast", attempt, err)
		}
		if got := transfers.Load() - before; got != 1 || len(gotConn) != 1 {
			t.Fatalf("attempt %d: the wallet received the transfer %d times over %d connections (reused %v), want once",
				attempt, got, len(gotConn), gotConn)
		}
		reused = gotConn[0]
	}
	if !reused {
		t.Fatalf("no transfer went over a reused connection (%d connections); the retry path was not exercised", conns.Load())
	}
}
