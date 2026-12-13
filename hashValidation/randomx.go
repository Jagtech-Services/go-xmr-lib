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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Jagtech-Services/go-xmr-lib/internal/httpclient"
)

// DefaultRXVerifierTimeout bounds every GET /info and POST /hash request an
// RXVerifier issues. POST /seed has its own, longer bound:
// DefaultRXVerifierSeedTimeout.
//
// The zero-value http.Client this type previously used had NO timeout at all,
// so a single hung request against randomx-service (GC pause, seed-cache
// thrash under memory pressure, etc.) blocked the calling goroutine forever.
// In go-crypto-pool that goroutine is a slot in a bounded share-validation
// worker pool, so every hang permanently consumed a worker until the pool
// saturated with near-idle CPU.
//
// A RandomX hash round-trip against a healthy daemon completes in
// milliseconds, so ten seconds is ample for /hash and /info. Loading a seed
// takes longer, about 15 to 30 seconds in full-memory mode, and what a hash
// does meanwhile depends on the daemon. randomx-service up to 1.1.0 starts a
// load only once every other connection to it has ended, and from the push
// until the load is done it answers no request on a new connection, so a
// hash sent on one meanwhile can fail with this timeout. From 1.2.0 the fork
// keeps serving the seeds it holds and answers a hash for any other seed,
// the one being loaded included, at once: with 422, or with 403 until it has
// loaded its first seed. The verifier then pushes that seed, which joins the
// load and is bounded by SeedTimeout instead of this timeout, and retries
// the hash once. Pushing the next epoch's seed before it is needed (see the
// README's "Pre-warming the next seed") keeps that wait away from the epoch
// change. Otherwise a slow answer means the daemon is stuck, and the caller
// needs the call to fail rather than lose a worker.
const DefaultRXVerifierTimeout = 10 * time.Second

// DefaultRXVerifierSeedTimeout bounds every POST /seed request an RXVerifier
// issues, unless changed with SetSeedTimeout.
//
// /seed answers only once the daemon holds the seed. In randomx-service's
// default full-memory mode that means building a 2 GiB dataset, which took
// 14 to 30 seconds on a 4-vCPU host; light mode and many-core hosts are
// faster, small or busy hosts slower. A daemon that builds one seed at a time
// also makes a /seed for a seed that is already being built wait for that
// build. Two minutes covers that with room to spare while still ending a
// request to a daemon that is truly stuck.
const DefaultRXVerifierSeedTimeout = 2 * time.Minute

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
//
// IdleConnTimeout is also left alone, at 90 seconds, although randomx-service
// closes a connection that has been idle for 5. A timeout below 5 seconds
// here would save no connection: the service closes each of those a moment
// later anyway, and connections used every 4 to 5 seconds would be opened
// anew each time instead of reused. It would also tie this client to a
// constant of one server build, and would not cover a transport the caller
// supplies. What the difference between the two timeouts can cause, a
// request written to a connection just as the service closes it, is handled
// per request instead: see allowResend.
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

	// seedMu guards seeds, seedSlots, seedGen, failSeq, failures, algorithm
	// and observedAlgorithm. One RXVerifier is shared by all the goroutines
	// of a caller's validation worker pool, so every read and write of these
	// fields has to be synchronized. It is an RWMutex because the common
	// case by far is Hash observing a seed that is already known to be
	// loaded (a pure read); a plain Mutex would serialize otherwise fully
	// parallel Hash calls on that path.
	seedMu sync.RWMutex
	// seeds are the seeds this verifier believes the daemon holds, most
	// recently pushed first, at most seedSlots of them.
	seeds     []knownSeed
	seedSlots int
	// seedGen counts successful POST /seed calls made by this verifier. Each
	// known seed records the count at which it was pushed, which lets a
	// goroutine that queued up behind another goroutine's reseed tell that
	// the reseed it wanted has already happened.
	seedGen uint64
	// failSeq counts the failed POST /seed calls recorded in failures.
	failSeq uint64
	// failures holds the most recent failed push of each of a few seeds,
	// newest first, until that seed is pushed successfully. A caller that
	// queued for a push lets a failure recorded after it queued stand for
	// its own push; see reseed.
	failures []seedFailure
	// algorithm is the variant HashWithContext asks for; empty leaves the
	// choice to the daemon.
	algorithm string
	// observedAlgorithm is the variant of the first 200 answer to a request
	// that named no variant (rx/0 if it had no RandomX-Algorithm header);
	// see ObservedAlgorithm.
	observedAlgorithm string

	// seedTimeout bounds each POST /seed, in nanoseconds; see SetSeedTimeout.
	seedTimeout atomic.Int64

	// reseedLock serializes POST /seed, so that callers that need the same
	// seed at the same time send one push and share its outcome, success or
	// failure (see reseed). randomx-service up to 1.1.0 answers no request
	// on a new connection while a seed load is pending, and upstream loads
	// the seed again on every /seed, even one it holds, so N identical
	// pushes could stall hashing N times over. From 1.2.0 the fork keeps
	// hashing with the seeds it holds while it loads another, builds one
	// seed at a time and makes a /seed for a seed it is already loading join
	// that load, so a second identical push would only wait for the same
	// build. It is a 1-slot channel rather than a mutex so a waiter can
	// still give up when its context is done.
	reseedLock chan struct{}

	// testHookReseedQueued, if set, is called by reseed before it waits for
	// reseedLock. Tests set it before the verifier is used.
	testHookReseedQueued func()
}

// knownSeed is a seed the daemon is believed to hold, and the value of
// RXVerifier.seedGen when this verifier pushed it (0 if it was only declared
// with SetCurrentSeed).
type knownSeed struct {
	seed []byte
	gen  uint64
}

// seedFailure is a failed push of seed: the error it returned, and the value
// of RXVerifier.failSeq it was recorded at.
type seedFailure struct {
	seed []byte
	seq  uint64
	err  error
}

// NewRXVerifier returns a RXVerifier instance, which is used to wrap a connection to the RandomX verificaton daemon.
// It expects a server argument, which should be the HTTP interface including the port, but this is optional if
// the daemon is running on the default port/localhost bindings.
//
// The returned verifier bounds /hash and /info requests with
// DefaultRXVerifierTimeout and /seed requests with
// DefaultRXVerifierSeedTimeout, and uses a connection-pooled transport (see
// DefaultRXVerifierMaxIdleConnsPerHost); use NewRXVerifierWithTimeout to pick
// a different bound, SetSeedTimeout to change the /seed bound, or
// NewRXVerifierWithTransport to supply your own transport.
func NewRXVerifier(server string) *RXVerifier {
	return NewRXVerifierWithTimeout(server, DefaultRXVerifierTimeout)
}

// NewRXVerifierWithTimeout behaves like NewRXVerifier but lets the caller set
// the per-request timeout on the verifier's own HTTP client. A timeout of zero
// or less falls back to DefaultRXVerifierTimeout -- an unbounded client is
// never a valid configuration for this type.
//
// The timeout bounds /hash and /info. /seed starts out bounded by the larger
// of timeout and DefaultRXVerifierSeedTimeout; see SetSeedTimeout.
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
//
// The verifier's client never follows redirects, whatever the transport:
// randomx-service does not send them, so a 3xx is returned as a *StatusError
// wrapping ErrInvalidResponse.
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
	v := &RXVerifier{
		httpSession: &http.Client{
			Timeout: timeout,
			// Explicit transport: a nil Transport here falls back to
			// http.DefaultTransport and its MaxIdleConnsPerHost of 2, which
			// throttled concurrent validation to connection-churn speed.
			Transport: transport,
			// randomx-service never redirects. Following one would re-send
			// the input and its RandomX-Seed and RandomX-Algorithm headers to
			// another host and take that host's answer as the hash.
			CheckRedirect: httpclient.RefuseRedirects,
		},
		uri:        strings.TrimRight(server, "/"),
		seedSlots:  1,
		reseedLock: make(chan struct{}, 1),
	}
	v.seedTimeout.Store(int64(max(timeout, DefaultRXVerifierSeedTimeout)))
	return v
}

// SetSeedTimeout sets how long a POST /seed may take before it is abandoned.
// A value of zero or less restores DefaultRXVerifierSeedTimeout. It is safe
// to call concurrently with every other method and applies to requests that
// start afterwards.
//
// The bound is applied as a deadline on the request's context, so a caller's
// context that ends sooner still ends the request sooner. /hash and /info
// keep the timeout the verifier was constructed with.
func (s *RXVerifier) SetSeedTimeout(d time.Duration) {
	if d <= 0 {
		d = DefaultRXVerifierSeedTimeout
	}
	s.seedTimeout.Store(int64(d))
}

// SeedTimeout returns the bound on a POST /seed; see SetSeedTimeout.
func (s *RXVerifier) SeedTimeout() time.Duration {
	return time.Duration(s.seedTimeout.Load())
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
// Deprecated: use HashWithContext. Hash uses context.Background(), so only
// the verifier's own timeouts bound its requests: the client timeout for
// /hash and SeedTimeout for a /seed it has to send first. Waiting for another
// goroutine's /seed to finish has no bound of its own.
func (s *RXVerifier) Hash(input []byte, seed []byte) ([]byte, error) {
	return s.HashWithContext(context.Background(), input, seed)
}

// HashWithContext sends input to the verification daemon and returns the raw
// 32 byte RandomX hash, aborting the request as soon as ctx is done.
//
// What is returned is the RAW RandomX hash for the variant chosen with
// SetAlgorithm, or for the daemon's default variant if none was chosen (see
// CheckAlgorithm). With none chosen, the daemon's answers must keep standing
// for the same variant, an answer without the RandomX-Algorithm header
// counting as rx/0 (see ObservedAlgorithm). Use
// HashAlgorithmWithContext to pick the variant per call.
// It is not a PoW commitment: where the chain compares a commitment against
// the difficulty, pass the result through Commitment.
//
// A non-nil error never means "the share is invalid". ErrInvalidBody,
// ErrPayloadTooLarge and ErrBadHeader mean the request itself was rejected and
// will be rejected again; every other error is an infrastructure failure. The
// returned hash is non-nil and exactly HashSize bytes whenever err is nil.
//
// If the daemon turns out not to hold the seed this call needs (it restarted
// and answers 403, or the seed was evicted, never pushed or, from
// randomx-service 1.2.0, is still being loaded, and it answers 422) the seed
// is pushed again and the hash retried exactly once. The push returns once
// the daemon holds the seed, so the call can take as long as loading it,
// bounded by SeedTimeout and ctx.
//
// Upstream randomx-service holds one seed, so hashing against two seeds
// through it rebuilds the dataset on every switch. The Jagtech fork holds
// several (see SetSeedSlots), which makes alternating between that many seeds
// free.
func (s *RXVerifier) HashWithContext(ctx context.Context, input []byte, seed []byte) ([]byte, error) {
	return s.hash(ctx, s.Algorithm(), input, seed)
}

// HashAlgorithmWithContext is HashWithContext for an explicit RandomX variant
// (AlgorithmRX0 or AlgorithmRX2), regardless of SetAlgorithm. It lets one
// verifier, and one daemon, validate work on both sides of a fork: route each
// share by the variant of the block it was mined for.
//
// The daemon must be one that selects the variant per request and confirms
// it, such as the Jagtech fork of randomx-service from v1.1.0. If the
// response does not confirm the requested variant the hash is discarded and
// an error wrapping ErrAlgorithmMismatch is returned, so an older daemon that
// ignores the request can never have its rx/0 hash mistaken for rx/2.
func (s *RXVerifier) HashAlgorithmWithContext(ctx context.Context, algorithm string, input []byte, seed []byte) ([]byte, error) {
	if !knownAlgorithm(algorithm) {
		return nil, fmt.Errorf("%w: %q", ErrUnknownAlgorithm, algorithm)
	}
	return s.hash(ctx, algorithm, input, seed)
}

// hash implements the Hash* methods. An empty algorithm leaves the variant to
// the daemon.
func (s *RXVerifier) hash(ctx context.Context, algorithm string, input []byte, seed []byte) ([]byte, error) {
	if len(seed) == 0 {
		return nil, ErrEmptySeed
	}
	if _, matches := s.seedState(seed); !matches {
		if err := s.reseed(ctx, seed, false, 0); err != nil {
			return nil, err
		}
	}
	// A push that completes after this point may already have healed a 403
	// or 422 this request gets; see reseed.
	sentAt := s.pushCount()
	hash, err := s.doHash(ctx, algorithm, input, seed)

	// PRODUCTION INCIDENT (2026-10-11, jagtech sxmr/Tari leaf fleet): the
	// check above only catches a seed CHANGE from this verifier's own point of
	// view. If randomx-service restarts underneath this process it answers
	// every /hash with 403 until it is seeded again, and if the seed was
	// evicted (another client pushed more seeds than the daemon has slots) it
	// answers 422 -- while this verifier's cache still says the seed is there. There is no reconnect event to hook for an HTTP client,
	// so those two statuses are the only signal that the cache is stale. Push
	// the seed unconditionally and retry once. Deterministic request errors
	// (400/413/415) are never retried.
	if errors.Is(err, ErrNotInitialized) || errors.Is(err, ErrBadSeed) {
		if rerr := s.reseed(ctx, seed, true, sentAt); rerr != nil {
			return nil, rerr
		}
		return s.doHash(ctx, algorithm, input, seed)
	}
	return hash, err
}

// allowResend marks req, a POST, as safe to send a second time.
//
// randomx-service closes a keep-alive connection that has had no request for
// 5 seconds, and the verifier's transport keeps an idle connection for longer
// (90 seconds by default). A request can therefore be written to a connection
// just as the service closes it. net/http sends a request again by itself, on
// another connection, when a connection it had used before fails like that
// before the first byte of an answer. It does so for a POST only if the
// request has an Idempotency-Key header; without one the caller gets the
// transport's error (EOF, or "server closed idle connection") although the
// service and the request are fine. A header entry with no value counts and
// is not sent, so the requests on the wire are unchanged.
//
// Both requests are safe to repeat, also when the service did get the first
// one (a connection can fail for other reasons): a hash depends only on its
// input, seed and variant, and pushing a seed twice loads it once (the fork)
// or twice with the same result (upstream). A request that failed on a
// connection opened for it is not sent again, and neither is one whose
// context is done.
func allowResend(req *http.Request) {
	req.Header["Idempotency-Key"] = nil
}

// doHash issues the actual POST /hash request and decodes the response. It
// assumes the caller has already ensured (or deliberately skipped ensuring)
// that the daemon has the right seed loaded.
func (s *RXVerifier) doHash(ctx context.Context, algorithm string, input []byte, seed []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.uri+"/hash", bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	allowResend(req)
	req.Header.Set("Content-Type", "application/x.randomx+bin")
	req.Header.Set("RandomX-Seed", hex.EncodeToString(seed))
	if algorithm != "" {
		req.Header.Set(algorithmHeader, algorithm)
	}
	resp, err := s.httpSession.Do(req)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusOK:
		got := resp.Header.Get(algorithmHeader)
		if algorithm == "" {
			if err := s.observeDefaultAlgorithm(got); err != nil {
				return nil, err
			}
		} else if !strings.EqualFold(got, algorithm) {
			// A daemon that predates the header ignores it and answers with
			// its only variant. Whatever came back is then not what was
			// asked for.
			if got == "" {
				got = "no " + algorithmHeader + " response header (daemon does not select the variant per request)"
			}
			return nil, fmt.Errorf("%w: %s was asked for %s and answered with %s", ErrAlgorithmMismatch, s.uri, algorithm, got)
		}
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
// only SeedTimeout bounds its request. Waiting for another goroutine's /seed
// to finish has no bound of its own.
func (s *RXVerifier) NewSeed(input []byte) error {
	return s.NewSeedWithContext(context.Background(), input)
}

// NewSeedWithContext sets the seed value into the remote daemon and updates the
// local seed directly, aborting the request as soon as ctx is done.
//
// This is a no-op (returns nil without touching the wire) when input is
// already one of the seeds this verifier believes the daemon holds: that is the steady-state optimization
// this type exists for (don't re-POST the same seed on every job fetch). Use
// ForceSeedWithContext to push regardless of the cache.
//
// A verifier makes one push at a time. If another goroutine's push of input
// ends while this call waits for its turn, this call takes that push's
// outcome instead of sending input again: nil if it succeeded, its error if
// it failed. A push that ended because its own caller's context was done is
// not passed on; this call then pushes input itself.
func (s *RXVerifier) NewSeedWithContext(ctx context.Context, input []byte) error {
	if len(input) == 0 {
		return ErrEmptySeed
	}
	if _, matches := s.seedState(input); matches {
		return nil
	}
	return s.reseed(ctx, input, false, 0)
}

// ForceSeedWithContext POSTs input to /seed even when this verifier's cache
// says the daemon already holds it. Use it when the caller knows the daemon's
// state was reset out from under the cache; HashWithContext already does this
// by itself on a 403 or 422. It sends nothing only if a push of input by
// another goroutine of this verifier ended after this call began, while this
// one waited for its turn: this call then returns nil if that push succeeded
// and its error if it failed (see NewSeedWithContext).
func (s *RXVerifier) ForceSeedWithContext(ctx context.Context, input []byte) error {
	if len(input) == 0 {
		return ErrEmptySeed
	}
	return s.reseed(ctx, input, true, s.pushCount())
}

// reseed pushes seed to the daemon, one caller at a time.
//
// Without force, a cache that holds seed once the caller has the lock means
// another goroutine got there first, and the push is skipped.
//
// With force the cache is known to be stale, so holding seed proves nothing.
// since is pushCount when the caller's evidence of that began: when the
// /hash request that got a 403 or 422 was sent, or when ForceSeedWithContext
// was called. The push is skipped only if this verifier pushed seed after
// that, which is when its generation is greater than since; a seed declared
// with SetCurrentSeed and never pushed has generation 0, which never counts.
//
// Counting from the send rather than from the answer keeps a restart storm to
// one push: every goroutine whose request was already in flight when the
// first heal completed skips its own, although its 403 may arrive after that
// heal. The cost is one narrow case. If the daemon loses the seed again
// between that heal and processing such a request, the request's one retry
// fails too, and the next call, which counts from its own send, pushes.
//
// A failure is shared the same way. If a push of seed failed after the
// caller queued for its turn, and seed has not been pushed successfully
// since, the caller returns that push's error without sending the seed
// again: it waited for that push, and repeating it at once would only keep
// the callers behind it waiting too, each for up to SeedTimeout. Callers
// that queue after the failure push again, so a daemon that keeps failing
// gets one push per wave of callers rather than one per caller. A push that
// ended because its own caller's ctx was done is not shared, as it says
// nothing about the daemon; one that ran out of SeedTimeout is.
//
// Waits for pushes of other seeds are not shared: a caller may wait for
// every push queued before it, each bounded by SeedTimeout, unless its ctx
// ends first.
func (s *RXVerifier) reseed(ctx context.Context, seed []byte, force bool, since uint64) error {
	queuedAt := s.failureCount()
	if s.testHookReseedQueued != nil {
		s.testHookReseedQueued()
	}
	select {
	case s.reseedLock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.reseedLock }()

	gen, matches := s.seedState(seed)
	if matches && (!force || gen > since) {
		return nil
	}
	if err := s.failureSince(seed, queuedAt); err != nil {
		return err
	}
	err := s.postSeedWithContext(ctx, seed)
	if err != nil && ctx.Err() == nil {
		s.recordFailure(seed, err)
	}
	return err
}

// failureCount returns how many failed pushes have been recorded so far.
func (s *RXVerifier) failureCount() uint64 {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return s.failSeq
}

// failureSince returns the error of the last failed push of seed if it was
// recorded after failureCount returned seq and seed has not been pushed
// successfully since, and nil otherwise.
func (s *RXVerifier) failureSince(seed []byte, seq uint64) error {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	for _, f := range s.failures {
		if bytes.Equal(f.seed, seed) {
			if f.seq > seq {
				return f.err
			}
			return nil
		}
	}
	return nil
}

// recordFailure records err as the outcome of the last push of seed. It
// keeps one failure per seed and at most one more seed than seedSlots; a
// failure dropped from the list only makes a caller queued for it push
// again.
func (s *RXVerifier) recordFailure(seed []byte, err error) {
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	s.failSeq++
	s.forgetFailureLocked(seed)
	s.failures = append([]seedFailure{{seed: bytes.Clone(seed), seq: s.failSeq, err: err}}, s.failures...)
	if limit := s.seedSlots + 1; len(s.failures) > limit {
		s.failures = s.failures[:limit]
	}
}

// forgetFailureLocked drops the recorded failure of seed, if any. Callers
// hold seedMu for writing.
func (s *RXVerifier) forgetFailureLocked(seed []byte) {
	for i, f := range s.failures {
		if bytes.Equal(f.seed, seed) {
			s.failures = slices.Delete(s.failures, i, i+1)
			return
		}
	}
}

// pushCount returns how many seeds this verifier has pushed so far, the
// generation the next push will exceed.
func (s *RXVerifier) pushCount() uint64 {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return s.seedGen
}

// postSeedWithContext issues the actual POST /seed request and, on success,
// updates the cached seed. Callers must hold reseedLock.
//
// The request is bounded by SeedTimeout rather than the client's Timeout,
// which is sized for /hash: a dataset build can take far longer.
func (s *RXVerifier) postSeedWithContext(ctx context.Context, input []byte) error {
	ctx, cancel := context.WithTimeout(ctx, s.SeedTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.uri+"/seed", bytes.NewReader(input))
	if err != nil {
		return err
	}
	allowResend(req)
	req.Header.Set("Content-Type", "application/x.randomx+bin")
	client := *s.httpSession // same transport and redirect policy
	client.Timeout = 0       // bounded by ctx instead
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusNoContent:
		s.seedMu.Lock()
		s.seedGen++
		s.rememberSeedLocked(input, s.seedGen)
		s.forgetFailureLocked(input)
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
//
// Like every request it leaves a keep-alive connection behind, and
// randomx-service up to 1.1.0 loads no seed while another connection to it is
// open (the fork from 1.2.0 has no such limit). When polling such a daemon,
// leave more than 5 seconds between calls: it closes a connection that has
// had no request for that long.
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

// algorithmHeader selects the RandomX variant of a /hash request and reports
// the variant used in its response.
const algorithmHeader = "RandomX-Algorithm"

func knownAlgorithm(algorithm string) bool {
	return algorithm == AlgorithmRX0 || algorithm == AlgorithmRX2
}

// SetAlgorithm chooses the RandomX variant HashWithContext (and Hash) ask the
// daemon for: AlgorithmRX0 or AlgorithmRX2. An empty string, the default,
// sends no choice and leaves it to the daemon, which is the only mode an
// upstream randomx-service understands.
//
// Every successful call, including one that sets the variant already in use,
// also forgets the variant remembered from the daemon's answers (see
// ObservedAlgorithm). After deliberately restarting the daemon with another
// default variant, call SetAlgorithm("") to accept it.
//
// See HashAlgorithmWithContext for what the daemon has to support.
func (s *RXVerifier) SetAlgorithm(algorithm string) error {
	if algorithm != "" && !knownAlgorithm(algorithm) {
		return fmt.Errorf("%w: %q", ErrUnknownAlgorithm, algorithm)
	}
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	s.algorithm = algorithm
	s.observedAlgorithm = ""
	return nil
}

// ObservedAlgorithm returns the variant of the first successful answer to a
// hash request that named no variant (HashWithContext or Hash with no
// SetAlgorithm choice), or "" if there has been none.
//
// The variant of an answer is its RandomX-Algorithm response header. An
// answer without the header counts as AlgorithmRX0: every randomx-service
// that does not send the header (upstream, and the Jagtech fork before
// v1.1.0) computes RandomX v1 and nothing else.
//
// Once a variant is remembered, every later answer to such a request must
// stand for the same one, compared without regard to case. An answer for
// another variant fails that call with ErrAlgorithmMismatch and returns no
// hash, so a daemon restarted with a different -algo cannot slip hashes of
// the wrong variant into share validation. Replacing a daemon that reports
// rx/0 with one that sends no header, or the other way round, is not a
// change; replacing one that reports rx/2 with one that sends no header is.
// The remembered value is kept until SetAlgorithm is called. Requests that
// name a variant (HashAlgorithmWithContext, or with SetAlgorithm set)
// neither set nor check it: their answer must confirm the variant asked for
// instead.
func (s *RXVerifier) ObservedAlgorithm() string {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return s.observedAlgorithm
}

// observeDefaultAlgorithm checks header, the RandomX-Algorithm header of a
// 200 answer to a request that named no variant, against the variant
// remembered from earlier answers, remembering it if there is none yet. A
// missing header stands for rx/0; see ObservedAlgorithm. Concurrent first
// answers agree on one of them: the first to take the write lock.
func (s *RXVerifier) observeDefaultAlgorithm(header string) error {
	got := header
	if got == "" {
		got = AlgorithmRX0
	}
	s.seedMu.RLock()
	seen := s.observedAlgorithm
	s.seedMu.RUnlock()
	if seen == "" {
		s.seedMu.Lock()
		if s.observedAlgorithm == "" {
			s.observedAlgorithm = got
		}
		seen = s.observedAlgorithm
		s.seedMu.Unlock()
	}
	if strings.EqualFold(got, seen) {
		return nil
	}
	reported := got
	if header == "" {
		reported = "no " + algorithmHeader + " response header (an rx/0 answer)"
	}
	return fmt.Errorf("%w: %s reported %s for a request that named no variant, after earlier answers stood for %s",
		ErrAlgorithmMismatch, s.uri, reported, seen)
}

// Algorithm returns the variant set with SetAlgorithm, or "" if the choice is
// left to the daemon.
func (s *RXVerifier) Algorithm() string {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return s.algorithm
}

// CheckAlgorithm asks the daemon whether HashWithContext on this verifier
// yields want (AlgorithmRX0 or AlgorithmRX2) and returns an error wrapping
// ErrAlgorithmMismatch if not.
//
// With no variant chosen (see SetAlgorithm) that means want is the daemon's
// default, and also the variant remembered from its answers if there is one
// (see ObservedAlgorithm). With one chosen, it must be want and the daemon
// must list it among the variants it selects per request. Call this once at startup so a
// verifier pointed at the wrong daemon, or at one too old to serve rx/2,
// fails loudly instead of rejecting every share.
func (s *RXVerifier) CheckAlgorithm(ctx context.Context, want string) error {
	info, err := s.InfoWithContext(ctx)
	if err != nil {
		return err
	}
	chosen := s.Algorithm()
	if chosen == "" {
		if info.Algorithm != want {
			return fmt.Errorf("%w: %s defaults to %q, want %q", ErrAlgorithmMismatch, s.uri, info.Algorithm, want)
		}
		if seen := s.ObservedAlgorithm(); seen != "" && !strings.EqualFold(seen, want) {
			return fmt.Errorf("%w: %s answered hash requests with %q, want %q", ErrAlgorithmMismatch, s.uri, seen, want)
		}
		return nil
	}
	if chosen != want {
		return fmt.Errorf("%w: verifier is set to %q, want %q", ErrAlgorithmMismatch, chosen, want)
	}
	if !info.Supports(want) {
		return fmt.Errorf("%w: %s does not select the variant per request (it offers %q, default %q), want %q",
			ErrAlgorithmMismatch, s.uri, info.Algorithms, info.Algorithm, want)
	}
	return nil
}

// SetSeedSlots tells the verifier how many seeds the daemon holds at once
// (-seeds on the Jagtech fork of randomx-service; upstream holds 1, which is
// also the default here). The verifier then remembers that many pushed seeds
// and stops re-POSTing /seed when calls alternate between them.
//
// A value that is too high is safe: a seed the daemon no longer holds answers
// 422 and is pushed again. Values below 1 are treated as 1.
func (s *RXVerifier) SetSeedSlots(n int) {
	if n < 1 {
		n = 1
	}
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	s.seedSlots = n
	if len(s.seeds) > n {
		s.seeds = s.seeds[:n]
	}
}

// SeedSlots returns the number of seeds this verifier tracks; see
// SetSeedSlots.
func (s *RXVerifier) SeedSlots() int {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	return s.seedSlots
}

// AdoptSeedSlots reads the daemon's seed slot count from /info and applies it
// with SetSeedSlots. A daemon that does not report one holds a single seed.
// It returns the count that was applied.
func (s *RXVerifier) AdoptSeedSlots(ctx context.Context) (int, error) {
	info, err := s.InfoWithContext(ctx)
	if err != nil {
		return 0, err
	}
	n := info.SeedSlots
	if n < 1 {
		n = 1
	}
	s.SetSeedSlots(n)
	return n, nil
}

// SetCurrentSeed is used to overwrite the current seed in an RXVerifier setup, this is largely for multithreaded
// implementations where multiple clients need to synchronize their seed across instances together.
//
// It replaces everything the verifier believes about the daemon's seeds with
// input alone, without touching the wire. The seed is copied, so the caller
// may reuse input afterwards. If input is a seed this verifier pushed itself,
// that is remembered, so declaring it again cannot hide a push that a
// goroutine healing a 403 or 422 is about to rely on.
func (s *RXVerifier) SetCurrentSeed(input []byte) {
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	var gen uint64
	for _, k := range s.seeds {
		if bytes.Equal(k.seed, input) {
			gen = k.gen
			break
		}
	}
	s.seeds = nil
	if input != nil {
		s.seeds = []knownSeed{{seed: bytes.Clone(input), gen: gen}}
	}
}

// CurrentSeed returns a copy of the seed this verifier most recently pushed to
// the daemon (or was given with SetCurrentSeed), or nil. It is safe for
// concurrent use.
func (s *RXVerifier) CurrentSeed() []byte {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	if len(s.seeds) == 0 {
		return nil
	}
	return bytes.Clone(s.seeds[0].seed)
}

// seedState reports, under the read lock, whether seed is one of the seeds the
// daemon is believed to hold and, if so, the generation it was pushed at.
func (s *RXVerifier) seedState(seed []byte) (gen uint64, matches bool) {
	s.seedMu.RLock()
	defer s.seedMu.RUnlock()
	for i := range s.seeds {
		if bytes.Equal(seed, s.seeds[i].seed) {
			return s.seeds[i].gen, true
		}
	}
	return 0, false
}

// rememberSeedLocked records seed as the most recently pushed one, dropping
// the oldest entries beyond seedSlots. Callers hold seedMu for writing.
//
// Eviction is by push order. The daemon evicts by last use instead, so the
// two can disagree about which seed went; that costs one 422 and one extra
// push, never a wrong hash, because every request names its seed.
func (s *RXVerifier) rememberSeedLocked(seed []byte, gen uint64) {
	kept := s.seeds[:0]
	for _, k := range s.seeds {
		if !bytes.Equal(k.seed, seed) {
			kept = append(kept, k)
		}
	}
	s.seeds = append([]knownSeed{{seed: bytes.Clone(seed), gen: gen}}, kept...)
	if len(s.seeds) > s.seedSlots {
		s.seeds = s.seeds[:s.seedSlots]
	}
}

// drainAndClose closes resp.Body on every code path, first draining a bounded
// amount of any unread remainder so the underlying connection can go back to
// the transport's keep-alive pool instead of being torn down.
func drainAndClose(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}
