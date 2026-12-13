package hashValidation

import (
	"errors"
	"fmt"
)

// Sentinel errors returned (wrapped) by RXVerifier. Match them with errors.Is.
//
// ErrInvalidBody, ErrPayloadTooLarge and ErrBadHeader mean the daemon rejected
// the request as sent, so repeating it cannot succeed. The rest describe the
// state of the daemon or the transport, not the input.
var (
	// ErrBadSeed is a 422: the daemon does not hold the requested seed.
	ErrBadSeed = errors.New("seed in the hashing daemon does not match provided seed")
	// ErrNotInitialized is a 403: the daemon has not been seeded.
	ErrNotInitialized = errors.New("hashing daemon not initialized")
	// ErrInvalidBody is a 400: the request body is malformed, or the daemon
	// does not know the requested variant.
	ErrInvalidBody = errors.New("invalid body")
	// ErrBadHeader is a 415: the Content-Type header was refused.
	ErrBadHeader = errors.New("bad content-type header")
	// ErrPayloadTooLarge is a 413: the input or seed exceeds the daemon's limit.
	ErrPayloadTooLarge = errors.New("the POST body is too large")
	// ErrInvalidResponse is any status or body the daemon's API does not
	// document, including every 5xx.
	ErrInvalidResponse = errors.New("unhandled response from verification daemon")
	// ErrEmptySeed is returned without touching the wire for a zero-length seed.
	ErrEmptySeed = errors.New("seed is empty")
	// ErrAlgorithmMismatch is returned by CheckAlgorithm, by a hash call
	// whose response does not confirm the variant that was asked for, and by
	// a hash call that named no variant whose response stands for a
	// different variant than earlier ones did (a response without the
	// RandomX-Algorithm header stands for rx/0; see
	// RXVerifier.ObservedAlgorithm). It is an infrastructure error; no hash
	// is returned with it.
	ErrAlgorithmMismatch = errors.New("verification daemon runs a different RandomX variant")
	// ErrUnknownAlgorithm is returned without touching the wire for a variant
	// name other than AlgorithmRX0 and AlgorithmRX2.
	ErrUnknownAlgorithm = errors.New("unknown RandomX variant")
	// ErrInvalidHashLength is returned by Commitment for a hash that is not
	// HashSize bytes long, such as the hash's hex text or a nil slice left by
	// an ignored error.
	ErrInvalidHashLength = errors.New("randomx hash is not 32 bytes")
)

// StatusError is the error for every non-success HTTP status from the daemon.
// It wraps one of the sentinel errors above and carries the status code.
type StatusError struct {
	// Op is the endpoint that was called: "hash", "seed" or "info".
	Op string
	// StatusCode is the HTTP status the daemon answered with.
	StatusCode int
	// Err is the sentinel error the status maps to.
	Err error
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("randomx-service /%s: HTTP %d: %v", e.Op, e.StatusCode, e.Err)
}

func (e *StatusError) Unwrap() error { return e.Err }

func statusError(op string, code int, err error) error {
	return &StatusError{Op: op, StatusCode: code, Err: err}
}
