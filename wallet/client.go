// Package wallet is a client for monero-wallet-rpc's JSON-RPC interface.
package wallet

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/Jagtech-Services/go-xmr-lib/internal/httpclient"
	"github.com/Jagtech-Services/go-xmr-lib/internal/jsonrpc"
)

// WalletHTTPClient is the *http.Client used by the package-level functions and
// by any Client whose HTTPClient is nil. It is exported so callers can replace
// it (e.g. to change the timeout or transport); http.DefaultClient has no
// timeout at all.
//
// The default 30s timeout is deliberately generous: monero-wallet-rpc's "transfer" call
// can legitimately take a while to build/sign/relay a transaction, and an overly
// aggressive client timeout would make ErrAmbiguousBroadcast outcomes (see errors.go)
// far more common than they need to be.
//
// It does not follow redirects: monero-wallet-rpc never sends one, so a 3xx
// comes from something in between and is returned as an *HTTPError. A
// replacement should keep that (set CheckRedirect to return
// http.ErrUseLastResponse); SendXMR refuses redirects whatever client it uses.
var WalletHTTPClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: httpclient.RefuseRedirects}

// RPCError is a JSON-RPC error object returned by monero-wallet-rpc, for
// example for insufficient funds. Its Error() is the wallet's message;
// retrieve it with errors.As to read the code.
type RPCError = jsonrpc.Error

// HTTPError is a response from monero-wallet-rpc with a non-2xx status.
type HTTPError = jsonrpc.HTTPError

// ErrNoEndpoint is returned when no wallet URL is configured.
var ErrNoEndpoint = jsonrpc.ErrNoEndpoint

// Client talks to one monero-wallet-rpc JSON-RPC endpoint. It is safe for
// concurrent use.
type Client struct {
	// URL is the JSON-RPC endpoint, e.g. "http://127.0.0.1:18083/json_rpc".
	URL string
	// HTTPClient is the client to use; nil means WalletHTTPClient. It is
	// never modified. SendXMR makes its request with a shallow copy that
	// refuses redirects, so a transfer is never replayed to another host.
	// Every other call uses the client as given, so its redirect policy
	// applies: Go's default follows up to 10 redirects, re-sending the call
	// (307, 308) to whatever host a redirect names or turning it into a GET
	// (301, 302, 303). monero-wallet-rpc never redirects; set CheckRedirect
	// to return http.ErrUseLastResponse, as WalletHTTPClient does, to get any
	// 3xx back as an *HTTPError instead.
	HTTPClient *http.Client
}

// NewClient returns a Client for the JSON-RPC endpoint at url.
func NewClient(url string) *Client {
	return &Client{URL: url}
}

// envClient is the Client behind the package-level functions: the endpoint in
// the MONERO_WALLET environment variable, read on every call.
func envClient() *Client {
	return &Client{URL: os.Getenv("MONERO_WALLET")}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return WalletHTTPClient
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	return jsonrpc.Call(ctx, c.httpClient(), "xmr wallet rpc", c.URL, method, params, out)
}

// SendXMR calls monero-wallet-rpc's "transfer" method to move funds out of the
// wallet. This is the money-moving call in this library.
//
// Callers MUST treat errors.Is(err, ErrAmbiguousBroadcast) specially: it means
// the transfer may have been broadcast even though this call returned an
// error, and retrying blindly can pay twice. Every failure is reported as
// ambiguous unless it is known that the wallet did not relay: the request was
// never sent, the connection could not be established, the request was
// refused with one of the HTTP statuses that mean it never reached
// wallet-rpc's handler (400, 401, 403, 404, 405, 407, 411, 413, 414 and 431;
// see transferRefusedStatuses in errors.go), or the wallet answered with one
// of the JSON-RPC error codes that monero-wallet-rpc only raises before it
// hands the transaction to the daemon (for example -17, not enough money; the
// full list and its source are on transferRefusedCodes). Any other JSON-RPC
// error is ambiguous: -38 (no connection to daemon), -4 (generic transfer
// error) and -1 (unknown error) can all be raised after the signed
// transaction was sent to monerod. Every other HTTP status (3xx, 408, 429,
// 5xx, ...), a timeout, a dropped connection and an unreadable response are
// ambiguous too.
//
// A JSON-RPC error is returned as an *RPCError, wrapped in
// ErrAmbiguousBroadcast when it is ambiguous; errors.As finds the *RPCError
// (and its code) either way, and the receipt's Error field is filled in.
//
// Every definitive outcome rests on one precondition the library cannot
// check: nothing between the caller and monero-wallet-rpc may retry or
// replay the transfer request. That covers the HTTP client's RoundTripper
// and every reverse proxy, service mesh, sidecar and load balancer on the
// way, for example Envoy or Istio with a retry policy (retry_on with
// per_try_timeout) or nginx with proxy_next_upstream ... non_idempotent.
// SendXMR classifies the one answer it receives. If an earlier copy of the
// request reached the wallet and was relayed, the copy that is answered
// either fails with a refusal code (-16, -17 or -37, because the funds are
// now locked), which SendXMR reports as definitive, or relays a second
// payment and is reported as one success; a retrying RoundTripper can also
// turn a delivered request into a final dial error. Behind such a layer no
// outcome is definitive: disable its retries for the wallet's endpoint.
// Neither SendXMR nor WalletHTTPClient resends a request that may have been
// delivered.
//
// A successful call returns nil only if the wallet reports a transaction hash
// and did not hand back a transaction set to sign. If it answers with an
// unsigned_txset (watch-only wallet) or a multisig_txset (multisig wallet),
// nothing was broadcast and SendXMR returns ErrNotRelayed, with the set in the
// receipt; with DoNotRelay set on such a wallet that is the expected outcome.
// A success response without a transaction hash is ambiguous (ErrNoTxHash
// wrapped in ErrAmbiguousBroadcast).
//
// To reconcile an ambiguous outcome, look for the transfer with GetTransfers
// (Out, Pending and Pool set, optionally bounded with MinHeight) and match on
// destination address and amount. Do not rely on PaymentID for this: current
// monero-wallet-rpc rejects any transfer that sets one.
func (c *Client) SendXMR(ctx context.Context, inXfer XMRWalletTransfer) (XMRTransferReceipt, error) {
	receipt := XMRTransferReceipt{}
	// A redirect would replay the transfer to another host (307, 308) or
	// read a GET's answer as its result (301, 302, 303). Refuse it, without
	// touching the caller's client; the 3xx then counts as ambiguous.
	hc := httpclient.WithoutRedirects(c.httpClient())
	if err := jsonrpc.Call(ctx, hc, "xmr wallet rpc", c.URL, "transfer", inXfer, &receipt); err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return receipt, classifyTransferError(err)
		}
		return XMRTransferReceipt{}, classifyTransferError(err)
	}
	return receipt, checkTransferResult(receipt)
}

// checkTransferResult turns a successful "transfer" response that does not
// describe a relayed transaction into an error.
//
// monero-wallet-rpc's fill_response (v0.18.5.4 and v0.19.0.0-beta.3.1) does
// not call commit_tx for a watch-only wallet, which answers with an
// unsigned_txset (and still fills tx_hash), or for a multisig wallet, which
// answers with a multisig_txset and no tx_hash. Either way nothing was
// broadcast, which is definitive. A response without a well-formed
// transaction hash and without either set, such as "result":null or
// "result":{} from something that is not wallet-rpc, says nothing about what
// happened, so it is ambiguous.
func checkTransferResult(receipt XMRTransferReceipt) error {
	r := receipt.Result
	if nonEmpty(r.UnsignedTxset) || nonEmpty(r.MultisigTxset) {
		return ErrNotRelayed
	}
	if !isTxHash(r.TxHash) {
		return &ambiguousBroadcastError{cause: fmt.Errorf("%w (tx_hash %q)", ErrNoTxHash, r.TxHash)}
	}
	return nil
}

func nonEmpty(s *string) bool { return s != nil && *s != "" }

// isTxHash reports whether s is a 32 byte hash in hex, which is how
// monero-wallet-rpc reports a transaction hash.
func isTxHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}

// GetTransferByTxid calls monero-wallet-rpc's "get_transfer_by_txid" method. It is a
// read-only query, so unlike SendXMR its errors are not classified against
// ErrAmbiguousBroadcast -- a failure here just means "we couldn't look it up", not "we
// don't know if a transfer happened."
//
// accountIndex is optional; pass nil to omit it (monero-wallet-rpc defaults to account 0).
func (c *Client) GetTransferByTxid(ctx context.Context, txid string, accountIndex *int) (XMRGetTransferByTxidResponse, error) {
	result := XMRGetTransferByTxidResponse{}
	params := getTransferByTxidRequestParams{Txid: txid, AccountIndex: accountIndex}
	if err := c.call(ctx, "get_transfer_by_txid", params, &result); err != nil {
		if _, rejected := err.(*RPCError); rejected {
			return result, err
		}
		return XMRGetTransferByTxidResponse{}, err
	}
	return result, nil
}

// GetTransfers calls monero-wallet-rpc's "get_transfers" method. It is a read-only query,
// so unlike SendXMR its errors are not classified against ErrAmbiguousBroadcast -- a
// failure here just means "we couldn't look it up", not "we don't know if a transfer
// happened."
//
// This is the way to reconcile an ErrAmbiguousBroadcast outcome from SendXMR:
// list outgoing, pending and pool transfers and match on destination and
// amount.
func (c *Client) GetTransfers(ctx context.Context, params GetTransfersParams) (XMRGetTransfersResponse, error) {
	result := XMRGetTransfersResponse{}
	if err := c.call(ctx, "get_transfers", params, &result); err != nil {
		if _, rejected := err.(*RPCError); rejected {
			return result, err
		}
		return XMRGetTransfersResponse{}, err
	}
	return result, nil
}

// SaveWalletState calls monero-wallet-rpc's "store" method to flush wallet
// state to disk. A wallet that fails to store returns an *RPCError.
func (c *Client) SaveWalletState(ctx context.Context) error {
	return c.call(ctx, "store", nil, nil)
}

// SendXMR calls Client.SendXMR on the wallet named by the MONERO_WALLET
// environment variable. Read Client.SendXMR before using it.
func SendXMR(ctx context.Context, inXfer XMRWalletTransfer) (XMRTransferReceipt, error) {
	return envClient().SendXMR(ctx, inXfer)
}

// GetTransferByTxid calls Client.GetTransferByTxid on the wallet named by the
// MONERO_WALLET environment variable.
func GetTransferByTxid(ctx context.Context, txid string, accountIndex *int) (XMRGetTransferByTxidResponse, error) {
	return envClient().GetTransferByTxid(ctx, txid, accountIndex)
}

// GetTransfers calls Client.GetTransfers on the wallet named by the
// MONERO_WALLET environment variable.
func GetTransfers(ctx context.Context, params GetTransfersParams) (XMRGetTransfersResponse, error) {
	return envClient().GetTransfers(ctx, params)
}

// SaveWalletState calls Client.SaveWalletState on the wallet named by the
// MONERO_WALLET environment variable.
func SaveWalletState(ctx context.Context) error {
	return envClient().SaveWalletState(ctx)
}
