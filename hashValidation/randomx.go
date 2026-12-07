package hashValidation

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DefaultRXVerifierTimeout bounds every HTTP request an RXVerifier issues.
//
// The zero-value http.Client this type previously used had NO timeout at all,
// so a single hung request against randomx-service (GC pause, seed-cache
// thrash under memory pressure, etc.) blocked the calling goroutine forever.
// In go-crypto-pool that goroutine is a slot in a bounded share-validation
// worker pool, so every hang permanently consumed a worker until the pool
// saturated with near-idle CPU.
//
// A RandomX hash round-trip against a healthy daemon completes in
// milliseconds; nothing legitimate here takes ten seconds. If it does, the
// daemon is genuinely stuck and the caller needs the call to fail fast rather
// than lose a worker.
const DefaultRXVerifierTimeout = 10 * time.Second

// DefaultRXVerifierMaxIdleConnsPerHost is the keep-alive pool size this type's
// HTTP transport holds open per backend.
//
// Why this exists at all: an RXVerifier built on a bare &http.Client{} has a
// nil Transport, so net/http silently falls back to http.DefaultTransport,
// whose MaxIdleConnsPerHost is 2. Every RXVerifier only ever talks to a single
// host (one randomx-service daemon), and go-crypto-pool drives it from a
// bounded validation worker pool sized to runtime.NumCPU() -- so with the
// stdlib default, exactly 2 of those workers got to reuse a warm connection
// and every other worker paid a fresh connect()/accept()/teardown on every
// single Hash call, with the just-used connection thrown away instead of
// returned to the pool. That is connection churn masquerading as backend
// latency: the observed production symptom was the RandomX validation queue
// backing up while host CPU sat nearly idle, because most of the wall clock in
// the request path was socket setup rather than RandomX compute.
//
// Why 1024 specifically, rather than "a big number":
//
//   - The pool only ever needs one connection per concurrently in-flight
//     request, and concurrency here is capped by the caller's RandomX worker
//     pool. The largest real worker count deployed across the SXMR fleet today
//     is 128 (sxmr-phx-dump's runtime.NumCPU()), so 128 is the actual number
//     this has to cover.
//   - 1024 is 8x that, which leaves genuine headroom for an operator who
//     explicitly raises -randomx-workers past NumCPU (the flag allows it) and
//     for a process that runs more than one verifier against the same daemon,
//     without being effectively unbounded.
//   - The cost of the ceiling being generous is only the idle sockets actually
//     opened -- idle conns are reaped by IdleConnTimeout (90s, inherited from
//     http.DefaultTransport) and a few KB of kernel/socket state each. On a
//     loopback-only, high-frequency, short-request client that is nothing; an
//     idle-conn cap set below real concurrency, as the stdlib default was, is
//     what actually costs throughput.
//
// This is deliberately a finite, justified number and not an unbounded pool.
const DefaultRXVerifierMaxIdleConnsPerHost = 1024

// DefaultRXVerifierMaxIdleConns is the transport-wide idle connection ceiling.
//
// It is held equal to DefaultRXVerifierMaxIdleConnsPerHost on purpose: the
// global cap applies before the per-host cap, so leaving it at
// http.DefaultTransport's 100 would make 100 -- not 1024 -- the real limit for
// this transport. Since a verifier's transport only ever speaks to one
// randomx-service host, one shared value is the whole story.
const DefaultRXVerifierMaxIdleConns = DefaultRXVerifierMaxIdleConnsPerHost

// newPooledTransport returns the transport RXVerifier uses by default: a clone
// of http.DefaultTransport (so Proxy, DialContext, ForceAttemptHTTP2,
// IdleConnTimeout, TLSHandshakeTimeout and friends all keep their stdlib
// behaviour) with only the idle-connection ceilings raised.
//
// Note what is NOT set here: MaxConnsPerHost is left at 0 (unlimited).
// Bounding total connections per host would reintroduce exactly the failure
// being fixed -- workers blocking in the transport waiting for a connection
// slot. Concurrency is the caller's worker pool's job to bound; this
// transport's job is to make sure those workers get a warm socket.
func newPooledTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = DefaultRXVerifierMaxIdleConnsPerHost
	transport.MaxIdleConns = DefaultRXVerifierMaxIdleConns
	return transport
}

// Compile-time proof that the thin Hash/NewSeed/Info wrappers kept the exact
// signatures the published Validator interface requires, so this change is not
// breaking for existing consumers, and that the new *WithContext variants
// satisfy ValidatorWithContext.
var (
	_ Validator            = (*RXVerifier)(nil)
	_ ValidatorWithContext = (*RXVerifier)(nil)
)

type RXVerifier struct {
	httpSession *http.Client
	uri         string

	// seedMu guards currentSeed. RXVerifier instances are shared across
	// go-crypto-pool's multi-goroutine validation pool, so every read and
	// write of currentSeed has to be synchronized. It is an RWMutex because
	// the common case by far is Hash observing a seed that already matches
	// (a pure read); a plain Mutex would serialize otherwise fully parallel
	// Hash calls on that path.
	seedMu      sync.RWMutex
	currentSeed []byte
	// seedGen counts successful POST /seed calls made by this verifier. It is
	// guarded by seedMu and lets a goroutine that queued up behind another
	// goroutine's reseed tell that the reseed it wanted has already happened.
	seedGen uint64

	// reseedLock serializes POST /seed. randomx-service's /seed is exclusive
	// on the daemon side (it pauses every hash until the cache is rebuilt),
	// so letting N workers each fire their own identical reseed only stalls
	// validation N times over. It is a 1-slot channel rather than a mutex so
	// a waiter can still give up when its context is done.
	reseedLock chan struct{}
}

// NewRXVerifier returns a RXVerifier instance, which is used to wrap a connection to the RandomX verificaton daemon.
// It expects a server argument, which should be the HTTP interface including the port, but this is optional if
// the daemon is running on the default port/localhost bindings.
//
// The returned verifier's HTTP client carries DefaultRXVerifierTimeout and a
// connection-pooled transport (see DefaultRXVerifierMaxIdleConnsPerHost); use
// NewRXVerifierWithTimeout to pick a different bound, or
// NewRXVerifierWithTransport to supply your own transport.
func NewRXVerifier(server string) *RXVerifier {
	return NewRXVerifierWithTimeout(server, DefaultRXVerifierTimeout)
}

// NewRXVerifierWithTimeout behaves like NewRXVerifier but lets the caller set
// the per-request timeout on the verifier's own HTTP client. A timeout of zero
// or less falls back to DefaultRXVerifierTimeout -- an unbounded client is
// never a valid configuration for this type.
//
// The returned verifier's client uses the connection-pooled transport
// described on DefaultRXVerifierMaxIdleConnsPerHost, never the stdlib default
// transport.
func NewRXVerifierWithTimeout(server string, timeout time.Duration) *RXVerifier {
	return NewRXVerifierWithTransport(server, timeout, nil)
}

// NewRXVerifierWithTransport behaves like NewRXVerifierWithTimeout but lets the
// caller supply the http.RoundTripper the verifier's client will use, so a
// deployment with a concurrency profile the defaults here don't suit (or one
// that wants to wrap the transport for metrics/tracing) can tune it without
// waiting on a go-xmr-lib release.
//
// A nil transport means "use the library default", which is the pooled
// transport from newPooledTransport -- so passing nil is identical to calling
// NewRXVerifierWithTimeout. Callers building their own *http.Transport should
// clone http.DefaultTransport and raise MaxIdleConnsPerHost/MaxIdleConns
// rather than starting from a zero-value transport, and must not leave those
// at the stdlib defaults (2 and 100) for a high-concurrency validation pool.
func NewRXVerifierWithTransport(server string, timeout time.Duration, transport http.RoundTripper) *RXVerifier {
	if len(server) == 0 {
		server = "http://127.0.0.1:39093"
	}
	if timeout <= 0 {
		timeout = DefaultRXVerifierTimeout
	}
	if transport == nil {
		transport = newPooledTransport()
	}
	return &RXVerifier{
		httpSession: &http.Client{
			Timeout: timeout,
			// Explicit transport: a nil Transport here falls back to
			// http.DefaultTransport and its MaxIdleConnsPerHost of 2, which
			// throttled concurrent validation to connection-churn speed.
			Transport: transport,
		},
		uri:        strings.TrimRight(server, "/"),
		reseedLock: make(chan struct{}, 1),
	}
}

// HashSize is the length in bytes of a RandomX hash.
const HashSize = 32

// maxHashBody bounds how much of a /hash response is read. A well-formed body
// is 64 hex characters; anything larger is not a hash.
const maxHashBody = 256

// maxInfoBody bounds how much of an /info response is read.
const maxInfoBody = 64 << 10

// Hash performs an actual round of hashing against a given input, for RandomX, this sends it off to the verifier.
//
// Deprecated: use HashWithContext. Hash uses context.Background(), so the
// call is bounded only by the verifier's http.Client timeout.
func (s *RXVerifier) Hash(input []byte, seed []byte) ([]byte, error) {
	return s.HashWithContext(context.Background(), input, seed)
}

// HashWithContext sends input to the verification daemon and returns the raw
// 32 byte RandomX hash, aborting the request as soon as ctx is done.
//
// What is returned is the RAW RandomX hash for whichever variant the daemon
// behind this verifier runs (see CheckAlgorithm). It is not a PoW commitment:
// where the chain compares a commitment against the difficulty, pass the
// result through Commitment.
//
// A non-nil error never means "the share is invalid". ErrInvalidBody,
// ErrPayloadTooLarge and ErrBadHeader mean the request itself was rejected and
// will be rejected again; every other error is an infrastructure failure. The
// returned hash is non-nil and exactly HashSize bytes whenever err is nil.
//
// The daemon holds one global seed. If it turns out not to hold the seed this
// call needs (it restarted and answers 403, or something else reseeded it and
// it answers 422) the seed is pushed again and the hash retried exactly once.
// Hashing against two different seeds through one daemon therefore works but
// reseeds on every switch; run one daemon per seed if both are needed at once.
func (s *RXVerifier) HashWithContext(ctx context.Context, input []byte, seed []byte) ([]byte, error) {
	if len(seed) == 0 {
		return nil, ErrEmptySeed
	}
	gen, matches := s.seedState(seed)
	if !matches {
		if err := s.reseed(ctx, seed, gen, false); err != nil {
			return nil, err
		}
		gen, _ = s.seedState(seed)
	}
	hash, err := s.doHash(ctx, input, seed)

	// PRODUCTION INCIDENT (2026-10-11, jagtech sxmr/Tari leaf fleet): the
	// check above only catches a seed CHANGE from this verifier's own point of
	// view. If randomx-service restarts underneath this process it answers
	// every /hash with 403 until it is seeded again, and if anything else
	// reseeds it, it answers 422 -- while this verifier's cache still says the
	// seed was pushed. There is no reconnect event to hook for an HTTP client,
	// so those two statuses are the only signal that the cache is stale. Push
	// the seed unconditionally and retry once. Deterministic request errors
	// (400/413/415) are never retried.
	if errors.Is(err, ErrNotInitialized) || errors.Is(err, ErrBadSeed) {
		if rerr := s.reseed(ctx, seed, gen, true); rerr != nil {
			return nil, rerr
		}
		return s.doHash(ctx, input, seed)
	}
	return hash, err
}

// doHash issues the actual POST /hash request and decodes the response. It
// assumes the caller has already ensured (or deliberately skipped ensuring)
// that the daemon has the right seed loaded.
func (s *RXVerifier) doHash(ctx context.Context, input []byte, seed []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.uri+"/hash", bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x.randomx+bin")
	req.Header.Set("RandomX-Seed", hex.EncodeToString(seed))
	resp, err := s.httpSession.Do(req)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusOK:
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxHashBody))
		if err != nil {
			return nil, err
		}
		hash, err := hex.DecodeString(string(bytes.TrimSpace(b)))
		if err != nil || len(hash) != HashSize {
			return nil, fmt.Errorf("%w: /hash returned a body that is not a %d byte hex hash", ErrInvalidResponse, HashSize)
		}
		return hash, nil
	case http.StatusBadRequest:
		return nil, statusError("hash", resp.StatusCode, ErrInvalidBody)
	case http.StatusForbidden:
		return nil, statusError("hash", resp.StatusCode, ErrNotInitialized)
	case http.StatusRequestEntityTooLarge:
		return nil, statusError("hash", resp.StatusCode, ErrPayloadTooLarge)
	case http.StatusUnsupportedMediaType:
		return nil, statusError("hash", resp.StatusCode, ErrBadHeader)
	case http.StatusUnprocessableEntity:
		return nil, statusError("hash", resp.StatusCode, ErrBadSeed)
	default:
		return nil, statusError("hash", resp.StatusCode, ErrInvalidResponse)
	}
}

// NewSeed sets the seed value into the remote daemon and updates the local seed directly.
//
// Deprecated: use NewSeedWithContext. NewSeed uses context.Background(), so
// the call is bounded only by the verifier's http.Client timeout.
func (s *RXVerifier) NewSeed(input []byte) error {
	return s.NewSeedWithContext(context.Background(), input)
}

// NewSeedWithContext sets the seed value into the remote daemon and updates the
// local seed directly, aborting the request as soon as ctx is done.
//
// This is a no-op (returns nil without touching the wire) when input already
// equals this verifier's cached seed: that is the steady-state optimization
// this type exists for (don't re-POST the same seed on every job fetch). Use
// ForceSeedWithContext to push regardless of the cache.
func (s *RXVerifier) NewSeedWithContext(ctx context.Context, input []byte) error {
	if len(input) == 0 {
		return ErrEmptySeed
	}
	gen, matches := s.seedState(input)
	if matches {
		return nil
	}
	return s.reseed(ctx, input, gen, false)
}

// ForceSeedWithContext POSTs input to /seed even when this verifier's cache
// says the daemon already holds it. Use it when the caller knows the daemon's
// state was reset out from under the cache; HashWithContext already does this
// by itself on a 403 or 422.
func (s *RXVerifier) ForceSeedWithContext(ctx context.Context, input []byte) error {
	if len(input) == 0 {
		return ErrEmptySeed
	}
	gen, _ := s.seedState(input)
	return s.reseed(ctx, input, gen, true)
}

// reseed pushes seed to the daemon, one caller at a time.
//
// observedGen is the seedGen the caller saw when it decided a reseed was
// needed. Once the caller holds the lock, a cache that matches seed means
// another goroutine got there first, and the push is skipped -- unless force
// is set and nothing has been pushed since observedGen, which is the case
// where the cache is what is stale.
func (s *RXVerifier) reseed(ctx context.Context, seed []byte, observedGen uint64, force bool) error {
	select {
	case s.reseedLock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.reseedLock }()

	gen, matches := s.seedState(seed)
	if matches && (!force || gen != observedGen) {
		return nil
	}
	return s.postSeedWithContext(ctx, seed)
}

// postSeedWithContext issues the actual POST /seed request and, on success,
// updates the cached seed. Callers must hold reseedLock.
func (s *RXVerifier) postSeedWithContext(ctx context.Context, input []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.uri+"/seed", bytes.NewReader(input))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x.randomx+bin")
	resp, err := s.httpSession.Do(req)
	if err != nil {
		return err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusNoContent:
		s.seedMu.Lock()
		s.currentSeed = bytes.Clone(input)
		s.seedGen++
		s.seedMu.Unlock()
		return nil
	case http.StatusBadRequest:
		return statusError("seed", resp.StatusCode, ErrInvalidBody)
	case http.StatusRequestEntityTooLarge:
		return statusError("seed", resp.StatusCode, ErrPayloadTooLarge)
	case http.StatusUnsupportedMediaType:
		return statusError("seed", resp.StatusCode, ErrBadHeader)
	default:
		return statusError("seed", resp.StatusCode, ErrInvalidResponse)
	}
}

// Info returns the information available from the /info endpoint in the daemon.
//
// Deprecated: use InfoWithContext. Info uses context.Background(), so the
// call is bounded only by the verifier's http.Client timeout.
func (s *RXVerifier) Info() (*ValidatorInfo, error) {
	return s.InfoWithContext(context.Background())
}

// InfoWithContext returns the information available from the /info endpoint in
// the daemon, aborting the request as soon as ctx is done.
func (s *RXVerifier) InfoWithContext(ctx context.Context) (*ValidatorInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.uri+"/info", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpSession.Do(req)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp)
	if resp.StatusCode != http.StatusOK {
		return nil, statusError("info", resp.StatusCode, ErrInvalidResponse)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxInfoBody))
	if err != nil {
		return nil, err
	}
	retVal := &ValidatorInfo{}
	if err = json.Unmarshal(b, retVal); err != nil {
		return nil, fmt.Errorf("%w: /info body is not valid JSON: %v", ErrInvalidResponse, err)
	}
	return retVal, nil
}

// CheckAlgorithm asks the daemon which RandomX variant it runs and returns an
// error wrapping ErrAlgorithmMismatch unless it is want (AlgorithmRX0 or
// AlgorithmRX2).
//
// A verifier is bound to one daemon and a daemon runs one variant, so a caller
// that has to validate both rx/0 and rx/2 work across a fork holds one
// verifier per variant and routes each share by its job's variant. Call this
// once at startup for each so a verifier pointed at the wrong daemon fails
// loudly instead of rejecting every share.
func (s *RXVerifier) CheckAlgorithm(ctx context.Context, want string) error {
	info, err := s.InfoWithContext(ctx)
	if err != nil {
		return err
	}
	if info.Algorithm != want {
		return fmt.Errorf("%w: %s runs %q, want %q", ErrAlgorithmMismatch, s.uri, info.Algorithm, want)
	}
	return nil
}

// SetCurrentSeed is used to overwrite the current seed in an RXVerifier setup, this is largely for multithreaded
// implementations where multiple clients need to synchronize their seed across instances together.
//
// The seed is copied, so the caller may reuse input afterwards.
func (s *RXVerifier) SetCurrentSeed(input []byte) {
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	s.currentSeed = bytes.Clone(input)
}

// CurrentSeed returns a copy of the seed this verifier believes the daemon is
// currently loaded with. It is safe for concurrent use.
func (s *RXVerifier) CurrentSeed() []byte {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return bytes.Clone(s.currentSeed)
}

// seedState reports the current reseed generation and whether seed is already
// the verifier's current seed, under the read lock.
func (s *RXVerifier) seedState(seed []byte) (gen uint64, matches bool) {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return s.seedGen, s.currentSeed != nil && bytes.Equal(seed, s.currentSeed)
}

// drainAndClose closes resp.Body on every code path, first draining a bounded
// amount of any unread remainder so the underlying connection can go back to
// the transport's keep-alive pool instead of being torn down.
func drainAndClose(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}
