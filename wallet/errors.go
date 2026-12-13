package wallet

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/Jagtech-Services/go-xmr-lib/internal/jsonrpc"
)

// ErrAmbiguousBroadcast is returned (wrapped) by SendXMR when the outcome of a transfer
// request is unknown: the request may have reached monero-wallet-rpc and been
// relayed/broadcast, but that could not be confirmed. Callers MUST NOT assume the
// transfer did not happen in this case -- reconcile with GetTransfers (matching on
// destination and amount) before retrying, to avoid paying twice.
//
// Use errors.Is(err, ErrAmbiguousBroadcast) to detect this condition. The underlying
// cause stays reachable through errors.Is / errors.As as well.
var ErrAmbiguousBroadcast = errors.New("xmr wallet rpc: ambiguous result, transaction may have been broadcast")

// ErrNotRelayed is returned by SendXMR when monero-wallet-rpc built the
// transfer but did not hand it to the daemon because the wallet cannot sign
// it alone: a watch-only wallet answers with an unsigned_txset and a multisig
// wallet with a multisig_txset. Nothing was broadcast, so this outcome is
// definitive. The receipt returned with it carries the set.
var ErrNotRelayed = errors.New("xmr wallet rpc: transfer not relayed: the wallet returned a transaction set to sign")

// ErrNoTxHash is returned by SendXMR, wrapped in ErrAmbiguousBroadcast, when
// the wallet answered "transfer" with a result but no transaction hash.
var ErrNoTxHash = errors.New("xmr wallet rpc: transfer result has no valid transaction hash")

// transferRefusedCodes is the allowlist of monero-wallet-rpc JSON-RPC error
// codes that prove a "transfer" call did not hand a transaction to the
// daemon. Every other code, including ones added by later wallet versions, is
// treated as ambiguous by SendXMR.
//
// A code proves this only for the request the wallet answered. If something
// on the way (a retrying proxy, mesh or load balancer, or a RoundTripper)
// sent the same request before and that copy was relayed, the answer to the
// retry is typically -16, -17 or -37 because the funds are now locked; see
// the precondition on SendXMR. The same holds for transferRefusedStatuses.
//
// Source: monero v0.18.5.4 (monero-project/monero tag v0.18.5.4) and the
// v0.19 stressnet beta (seraphis-migration/monero tag v0.19.0.0-beta.3.1),
// src/wallet/wallet_rpc_server.cpp on_transfer, validate_transfer,
// fill_response and handle_rpc_exception, src/wallet/wallet2.cpp commit_tx,
// and contrib/epee/include/net/http_server_handlers_map2.h. A code is listed
// only if, in both versions, every path that can make "transfer" return it
// runs before wallet2::commit_tx POSTs /sendrawtransaction:
//
//   - set directly by on_transfer, validate_transfer or the macros they
//     call, all of which return before create_transactions_2 runs: -2, -5,
//     -7, -13, -20, -48, -50, -51, -52 and (v0.19 only) -53;
//   - set by on_transfer after create_transactions_2 returned but before
//     fill_response runs: -16 (no transaction created), -18 (more than one
//     transaction);
//   - mapped by handle_rpc_exception from an exception type that, in both
//     versions, only wallet2::get_outs, transfer_selected,
//     transfer_selected_rct and create_transactions_2 throw, never commit_tx
//     or anything it calls: -16 tx_not_possible, -17 not_enough_money,
//     -19 not_enough_outs_to_mix, -20 zero_destination,
//     -37 not_enough_unlocked_money, -46 zero_amount;
//   - JSON-RPC protocol errors from epee, raised before on_transfer is
//     called: -32700 (parse error), -32600 (invalid request), -32601 (method
//     not found), -32602 (invalid params).
//
// Deliberately not listed, because commit_tx can raise them after the
// transaction left the wallet: -38 (no_connection_to_daemon: the
// /sendrawtransaction request failed or its answer was lost), -3 (daemon_busy:
// the daemon answered /sendrawtransaction with BUSY), -4 (the catch-all for
// every other exception, including tx_rejected and the post-send sanity
// checks) and -1 (unknown exceptions, and "Failed to save tx info" after the
// transaction was committed). A code of 0 (an exception that escaped
// on_transfer) is not listed either.
var transferRefusedCodes = map[int]string{
	-2:     "WRONG_ADDRESS",
	-5:     "WRONG_PAYMENT_ID",
	-7:     "DENIED",
	-13:    "NOT_OPEN",
	-16:    "TX_NOT_POSSIBLE",
	-17:    "NOT_ENOUGH_MONEY",
	-18:    "TX_TOO_LARGE",
	-19:    "NOT_ENOUGH_OUTS_TO_MIX",
	-20:    "ZERO_DESTINATION",
	-37:    "NOT_ENOUGH_UNLOCKED_MONEY",
	-46:    "ZERO_AMOUNT",
	-48:    "DISABLED",
	-50:    "NONZERO_UNLOCK_TIME",
	-51:    "IS_BACKGROUND_WALLET",
	-52:    "IS_BACKGROUND_SYNCING",
	-53:    "INVALID_FEE_PRIORITY",
	-32600: "invalid request",
	-32601: "method not found",
	-32602: "invalid params",
	-32700: "parse error",
}

// transferRefusedStatuses is the allowlist of HTTP statuses that prove a
// "transfer" request was refused before monero-wallet-rpc's JSON-RPC handler
// ran. Each is a refusal of the request as sent, answered by whichever server
// first looked at it, whether that is the wallet's HTTP server or a proxy in
// front of it, and none is sent after a request has been forwarded and acted
// on. The handler itself never answers with any of them: it reports a
// malformed or unknown call as HTTP 200 with a JSON-RPC error.
//
//   - 400 Bad Request: the request could not be parsed as HTTP.
//   - 401 Unauthorized, 407 Proxy Authentication Required: wallet-rpc's
//     --rpc-login or a proxy wants credentials; checked before dispatch.
//   - 403 Forbidden: refused by policy before dispatch.
//   - 404 Not Found: the URL is not the JSON-RPC endpoint.
//   - 405 Method Not Allowed: the method was refused.
//   - 411 Length Required, 413 Content Too Large, 414 URI Too Long,
//     431 Request Header Fields Too Large: refused before the body was read.
//
// Everything else is ambiguous, notably every 3xx (redirects are not
// followed, so the call reached a server that answered with one), 408 (Envoy
// and similar proxies answer it when the forwarded request's upstream has not
// replied in time), 409, 425, 429, 499, every 5xx (a gateway timing out on a
// wallet that went on to relay) and any status not listed here.
var transferRefusedStatuses = map[int]bool{
	http.StatusBadRequest:                  true,
	http.StatusUnauthorized:                true,
	http.StatusForbidden:                   true,
	http.StatusNotFound:                    true,
	http.StatusMethodNotAllowed:            true,
	http.StatusProxyAuthRequired:           true,
	http.StatusLengthRequired:              true,
	http.StatusRequestEntityTooLarge:       true,
	http.StatusRequestURITooLong:           true,
	http.StatusRequestHeaderFieldsTooLarge: true,
}

// classifyTransferError wraps err in ErrAmbiguousBroadcast unless it belongs to
// one of the few classes where the wallet is known not to have relayed.
//
// The default is "ambiguous" on purpose. Enumerating the ambiguous failures
// instead means every transport error nobody thought of is treated as a clean
// failure and retried, and a retried transfer is a double payment.
func classifyTransferError(err error) error {
	if transferDefinitelyNotRelayed(err) {
		return err
	}
	return &ambiguousBroadcastError{cause: err}
}

func transferDefinitelyNotRelayed(err error) bool {
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		_, refused := transferRefusedCodes[rpcErr.Code]
		return refused
	}

	var transport *jsonrpc.TransportError
	if !errors.As(err, &transport) {
		var httpErr *jsonrpc.HTTPError
		if errors.As(err, &httpErr) {
			return transferRefusedStatuses[httpErr.StatusCode]
		}
		var respErr *jsonrpc.ResponseError
		if errors.As(err, &respErr) {
			return false // the wallet got the request; what it did is unknown
		}
		return true // failed before anything was handed to the transport
	}

	// No response. The request cannot have been processed if the connection
	// was never established.
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var certErr *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	if errors.As(err, &certErr) || errors.As(err, &unknownAuthority) || errors.As(err, &hostnameErr) {
		return true
	}
	// net/http refuses these before dialing and has no typed error for them.
	msg := err.Error()
	return strings.Contains(msg, "unsupported protocol scheme") || strings.Contains(msg, "no Host in request URL")
}

// ambiguousBroadcastError wraps an underlying error while also exposing
// ErrAmbiguousBroadcast via Unwrap, so callers can use errors.Is against either.
type ambiguousBroadcastError struct {
	cause error
}

func (e *ambiguousBroadcastError) Error() string {
	return ErrAmbiguousBroadcast.Error() + ": " + e.cause.Error()
}

func (e *ambiguousBroadcastError) Unwrap() []error {
	return []error{ErrAmbiguousBroadcast, e.cause}
}
