package wallet

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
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
	var transport *jsonrpc.TransportError
	if !errors.As(err, &transport) {
		var httpErr *jsonrpc.HTTPError
		if errors.As(err, &httpErr) {
			// A 4xx is the wallet (or a proxy) refusing the request. A 5xx can
			// be a gateway timing out on a wallet that went on to relay.
			return httpErr.StatusCode >= 400 && httpErr.StatusCode < 500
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
