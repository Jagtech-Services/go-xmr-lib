package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// Well-formed transaction hashes for mock responses.
const (
	txHashA = "aa00000000000000000000000000000000000000000000000000000000000001"
	txHashB = "bb00000000000000000000000000000000000000000000000000000000000002"
)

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

// A JSON-RPC error from "transfer" is definitive only for the codes that
// monero-wallet-rpc raises before it hands the transaction to the daemon.
// Every other code, including codes that do not exist today, is ambiguous.
// Either way the *RPCError, with its code, stays reachable through errors.As
// and the receipt carries the error object.
func TestSendXMR_RPCErrorClassification(t *testing.T) {
	cases := []struct {
		code          int
		message       string
		wantAmbiguous bool
	}{
		{-2, "WALLET_RPC_ERROR_CODE_WRONG_ADDRESS: x", false},
		{-5, "Standalone payment IDs are obsolete", false},
		{-7, "Command unavailable in restricted mode.", false},
		{-13, "No wallet file", false},
		{-16, "No transaction created", false},
		{-17, "not enough money", false},
		{-18, "Transaction would be too large.  try /transfer_split.", false},
		{-19, "not enough outputs to mix", false},
		{-20, "Transaction has no destination", false},
		{-37, "not enough unlocked money", false},
		{-46, "destination amount is zero", false},
		{-48, "This wallet is multisig, and multisig is disabled.", false},
		{-50, "Transaction cannot have non-zero unlock time", false},
		{-51, "This command is disabled for background wallets.", false},
		{-52, "This command is disabled while background syncing.", false},
		{-53, "Invalid priority value.", false},
		{-32600, "Invalid Request", false},
		{-32601, "Method not found", false},
		{-32602, "Invalid params", false},
		{-32700, "Parse error", false},
		// Raised by wallet2::commit_tx after /sendrawtransaction was sent.
		{-38, "no connection to daemon", true},
		// The catch-all for every other exception, tx_rejected and the
		// post-send sanity checks included.
		{-4, "internal error: Bad output index in selected transfers: 7", true},
		// Unknown exceptions, and "Failed to save tx info" after the commit.
		{-1, "Failed to save tx info", true},
		// daemon_busy can be the daemon's answer to /sendrawtransaction.
		{-3, "daemon is busy", true},
		// An exception that escaped on_transfer leaves the code at zero.
		{0, "", true},
		// Codes this library does not know, including ones that exist but
		// "transfer" never returns.
		{-21, "Cannot create wallet. Already exists.", true},
		{-29, "This wallet is watch-only", true},
		{-54, "a code added by a later wallet version", true},
		{-32603, "Internal error", true},
		{1, "positive", true},
	}
	for _, tc := range cases {
		body := fmt.Sprintf(`{"id":"0","jsonrpc":"2.0","error":{"code":%d,"message":%q}}`, tc.code, tc.message)
		receipt, err := bodyServer(t, body).SendXMR(context.Background(), oneTransfer)
		if err == nil {
			t.Errorf("code %d: err = nil", tc.code)
			continue
		}
		if got := errors.Is(err, ErrAmbiguousBroadcast); got != tc.wantAmbiguous {
			t.Errorf("code %d: ambiguous = %v, want %v (err = %v)", tc.code, got, tc.wantAmbiguous, err)
		}
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != tc.code || rpcErr.Message != tc.message {
			t.Errorf("code %d: errors.As found %#v, want *RPCError{%d, %q}", tc.code, rpcErr, tc.code, tc.message)
		}
		if !tc.wantAmbiguous && err.Error() != tc.message {
			t.Errorf("code %d: definitive error text = %q, want the wallet's message %q", tc.code, err.Error(), tc.message)
		}
		if receipt.Error == nil || receipt.Error.Code != tc.code {
			t.Errorf("code %d: receipt.Error = %+v, want it populated", tc.code, receipt.Error)
		}
	}
}

// Every code on the allowlist is in the table above, so a code added to the
// list without a test, or a test without a list entry, fails here.
func TestTransferRefusedCodesAreAllTested(t *testing.T) {
	tested := map[int]bool{
		-2: true, -5: true, -7: true, -13: true, -16: true, -17: true, -18: true,
		-19: true, -20: true, -37: true, -46: true, -48: true, -50: true, -51: true,
		-52: true, -53: true, -32600: true, -32601: true, -32602: true, -32700: true,
	}
	for code := range transferRefusedCodes {
		if !tested[code] {
			t.Errorf("code %d is on the allowlist but not in TestSendXMR_RPCErrorClassification", code)
		}
	}
	for code := range tested {
		if _, ok := transferRefusedCodes[code]; !ok {
			t.Errorf("code %d is tested as definitive but not on the allowlist", code)
		}
	}
	for _, code := range []int{-38, -4, -3, -1, 0} {
		if _, ok := transferRefusedCodes[code]; ok {
			t.Errorf("code %d can be raised after the transaction was sent and must not be on the allowlist", code)
		}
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
	a := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"`+txHashA+`"}}`)
	b := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"`+txHashB+`"}}`)
	ra, errA := a.SendXMR(context.Background(), oneTransfer)
	rb, errB := b.SendXMR(context.Background(), oneTransfer)
	if errA != nil || errB != nil || ra.Result.TxHash != txHashA || rb.Result.TxHash != txHashB {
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
		_, _ = io.WriteString(w, `{"id":"0","jsonrpc":"2.0","result":{"amount":9223372036854775813,"fee":1,"tx_hash":"`+txHashA+`"}}`)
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

// A success response only counts as a payment if it names the transaction.
// A watch-only wallet (unsigned_txset, and tx_hash still filled in) or a
// multisig wallet (multisig_txset, no tx_hash) relayed nothing, which is
// definitive. A result with no usable hash says nothing about what happened.
func TestSendXMR_ResultWithoutRelayedTx(t *testing.T) {
	cases := []struct {
		name          string
		result        string
		wantNotRelay  bool
		wantAmbiguous bool
	}{
		{"result null", `null`, false, true},
		{"result empty", `{}`, false, true},
		{"empty tx_hash", `{"tx_hash":"","amount":1,"fee":1}`, false, true},
		{"short tx_hash", `{"tx_hash":"aa"}`, false, true},
		{"tx_hash not hex", `{"tx_hash":"zz00000000000000000000000000000000000000000000000000000000000001"}`, false, true},
		{"empty txsets", `{"tx_hash":"","unsigned_txset":"","multisig_txset":""}`, false, true},
		{"watch-only wallet", `{"tx_hash":"` + txHashA + `","unsigned_txset":"4d6f6e65726f20756e7369676e6564207478207365740a"}`, true, false},
		{"multisig wallet", `{"tx_hash":"","multisig_txset":"4d6f6e65726f206d756c74697369670a"}`, true, false},
	}
	for _, tc := range cases {
		receipt, err := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":`+tc.result+`}`).SendXMR(context.Background(), oneTransfer)
		if err == nil {
			t.Errorf("%s: err = nil, want an error", tc.name)
			continue
		}
		if got := errors.Is(err, ErrNotRelayed); got != tc.wantNotRelay {
			t.Errorf("%s: errors.Is(err, ErrNotRelayed) = %v, want %v (err = %v)", tc.name, got, tc.wantNotRelay, err)
		}
		if got := errors.Is(err, ErrAmbiguousBroadcast); got != tc.wantAmbiguous {
			t.Errorf("%s: ambiguous = %v, want %v (err = %v)", tc.name, got, tc.wantAmbiguous, err)
		}
		if tc.wantAmbiguous && !errors.Is(err, ErrNoTxHash) {
			t.Errorf("%s: err = %v, want it to wrap ErrNoTxHash", tc.name, err)
		}
		if tc.wantNotRelay && receipt.Result.UnsignedTxset == nil && receipt.Result.MultisigTxset == nil {
			t.Errorf("%s: the receipt lost the transaction set", tc.name)
		}
	}

	// A hot wallet asked not to relay still reports the hash it built.
	noRelay := true
	transfer := oneTransfer
	transfer.DoNotRelay = &noRelay
	receipt, err := bodyServer(t, `{"id":"0","jsonrpc":"2.0","result":{"tx_hash":"`+txHashA+`","unsigned_txset":"","multisig_txset":""}}`).SendXMR(context.Background(), transfer)
	if err != nil || receipt.Result.TxHash != txHashA {
		t.Fatalf("do_not_relay on a hot wallet: tx_hash %q err %v, want %s and no error", receipt.Result.TxHash, err, txHashA)
	}
}
