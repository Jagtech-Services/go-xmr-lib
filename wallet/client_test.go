package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func bodyServer(t *testing.T, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL)
}

var oneTransfer = XMRWalletTransfer{Destinations: []XMRPayment{{Amount: 1, Address: "a"}}}

// Once the wallet has the request, anything short of a readable answer leaves
// the outcome unknown.
func TestSendXMR_UnreadableResponseIsAmbiguous(t *testing.T) {
	for name, body := range map[string]string{
		"html from a proxy": "<html>proxy error</html>",
		"empty":             "",
		"truncated json":    `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"ab`,
		"no result":         `{"id":"0","jsonrpc":"2.0"}`,
	} {
		_, err := bodyServer(t, body).SendXMR(context.Background(), oneTransfer)
		if !errors.Is(err, ErrAmbiguousBroadcast) {
			t.Errorf("%s: err = %v, want ErrAmbiguousBroadcast", name, err)
		}
	}
}

// A JSON-RPC error is the wallet saying no. It carries the code and is not
// ambiguous.
func TestSendXMR_RPCErrorIsDefinitive(t *testing.T) {
	c := bodyServer(t, `{"id":"0","jsonrpc":"2.0","error":{"code":-17,"message":"not enough money"}}`)
	receipt, err := c.SendXMR(context.Background(), oneTransfer)
	if errors.Is(err, ErrAmbiguousBroadcast) {
		t.Fatalf("a JSON-RPC error was classified as ambiguous: %v", err)
	}
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -17 || err.Error() != "not enough money" {
		t.Fatalf("err = %#v, want *RPCError{-17, not enough money}", err)
	}
	if receipt.Error == nil || receipt.Error.Code != -17 {
		t.Fatalf("receipt.Error = %+v, want it populated", receipt.Error)
	}
}

// Failures before a connection exists cannot have reached the wallet.
func TestSendXMR_NotSentIsDefinitive(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + ln.Addr().String()
	ln.Close()
	for name, url := range map[string]string{
		"connection refused": refused,
		"bad scheme":         "ftp://127.0.0.1/json_rpc",
		"no endpoint":        "",
	} {
		_, err := NewClient(url).SendXMR(context.Background(), oneTransfer)
		if err == nil || errors.Is(err, ErrAmbiguousBroadcast) {
			t.Errorf("%s: err = %v, want a non-ambiguous error", name, err)
		}
	}
	if _, err := NewClient("").SendXMR(context.Background(), oneTransfer); !errors.Is(err, ErrNoEndpoint) {
		t.Errorf("no endpoint: err = %v, want ErrNoEndpoint", err)
	}
}

// "store" answering with a JSON-RPC error used to be reported as success.
func TestSaveWalletStateReportsRPCError(t *testing.T) {
	c := bodyServer(t, `{"id":"0","jsonrpc":"2.0","error":{"code":-1,"message":"disk full"}}`)
	var rpcErr *RPCError
	if err := c.SaveWalletState(context.Background()); !errors.As(err, &rpcErr) || rpcErr.Message != "disk full" {
		t.Fatalf("err = %v, want the wallet's JSON-RPC error", err)
	}
	if err := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":{}}`).SaveWalletState(context.Background()); err != nil {
		t.Fatalf("successful store: %v", err)
	}
}

// Two clients in one process reach two wallets; the environment is not consulted.
func TestClientsAreIndependentOfEnvironment(t *testing.T) {
	t.Setenv("MONERO_WALLET", "http://127.0.0.1:1")
	a := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"aa"}}`)
	b := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"bb"}}`)
	ra, errA := a.SendXMR(context.Background(), oneTransfer)
	rb, errB := b.SendXMR(context.Background(), oneTransfer)
	if errA != nil || errB != nil || ra.Result.TxHash != "aa" || rb.Result.TxHash != "bb" {
		t.Fatalf("got %q/%v and %q/%v", ra.Result.TxHash, errA, rb.Result.TxHash, errB)
	}
}

// Amounts are uint64 in Monero; values above 2^63 must survive both directions.
func TestAmountsAreUnsigned(t *testing.T) {
	const big = uint64(1<<63) + 5
	var seen struct {
		Params XMRWalletTransfer `json:"params"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&seen)
		_, _ = io.WriteString(w, `{"id":"0","jsonrpc":"2.0","result":{"amount":9223372036854775813,"fee":1,"tx_hash":"aa"}}`)
	}))
	defer srv.Close()
	receipt, err := NewClient(srv.URL).SendXMR(context.Background(), XMRWalletTransfer{Destinations: []XMRPayment{{Amount: big, Address: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	if seen.Params.Destinations[0].Amount != big || receipt.Result.Amount != big {
		t.Fatalf("sent %d, received %d, want %d", seen.Params.Destinations[0].Amount, receipt.Result.Amount, big)
	}
}
