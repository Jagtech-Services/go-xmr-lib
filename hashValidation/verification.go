package hashValidation

import "context"

type Validator interface {
	Hash(input []byte, seed []byte) ([]byte, error)
	NewSeed(input []byte) error
	SetCurrentSeed(input []byte)
	Info() (*ValidatorInfo, error)
}

// ValidatorWithContext is the context-aware counterpart of Validator. It is
// additive: Validator itself is deliberately unchanged so existing
// implementations and callers keep compiling, but a caller that needs its own
// deadline actually enforced on the wire (e.g. a bounded share-validation
// worker pool, where a hung request otherwise consumes a worker slot
// indefinitely) should depend on this interface instead.
type ValidatorWithContext interface {
	Validator
	HashWithContext(ctx context.Context, input []byte, seed []byte) ([]byte, error)
	NewSeedWithContext(ctx context.Context, input []byte) error
	InfoWithContext(ctx context.Context) (*ValidatorInfo, error)
}

// The values of ValidatorInfo.Mode.
const (
	// ModeFullMemory: the daemon holds a dataset for every seed slot.
	ModeFullMemory = "full-memory"
	// ModeLight: the daemon holds only a cache for every seed slot, and
	// every hash is several times slower. A daemon started for full memory
	// reports this if it had to fall back.
	ModeLight = "light"
)

// The values of SlotInfo.State.
const (
	// SlotReady: hashes with the slot's seed are served.
	SlotReady = "ready"
	// SlotBuilding: the slot's seed is being loaded. Hashes with it, and
	// with the seed the slot held before, are refused until it is ready.
	SlotBuilding = "building"
	// SlotEmpty: the slot holds no seed.
	SlotEmpty = "empty"
)

// SlotInfo is one seed slot of the daemon, as listed in ValidatorInfo.Slots.
type SlotInfo struct {
	// Slot is the slot's number, counted from 0.
	Slot int `json:"slot"`
	// State is SlotReady, SlotBuilding or SlotEmpty.
	State string `json:"state"`
	// Seed is the slot's seed in hex, or "" for an empty slot.
	Seed string `json:"seed"`
}

// ValidatorInfo is the body of GET /info.
//
// Build, RandomX, Mode, Flags, Slots, Builds, LastBuildMs, QueuedHashes and
// AbandonedRequests are reported by the Jagtech fork of randomx-service from
// 1.2.0. For a daemon that does not report them (upstream, and the fork up to
// 1.1.0) they are empty: "", 0 or nil. Build is never empty for a daemon that
// reports them, which tells a counter that is 0 from one that is not there.
type ValidatorInfo struct {
	RandomxService string `json:"randomx_service"`
	// Build is the git describe of the source the daemon was built from
	// ("unknown" if that was not known at build time), and RandomX that of
	// its RandomX library.
	Build   string `json:"build,omitempty"`
	RandomX string `json:"randomx,omitempty"`
	// Algorithm is the variant used for requests that do not name one.
	Algorithm string `json:"algorithm"`
	// Algorithms lists the variants a request may select. It is empty for a
	// daemon that serves only Algorithm, such as upstream randomx-service.
	Algorithms []string `json:"algorithms,omitempty"`
	Threads    int      `json:"threads"`
	// Mode is ModeFullMemory or ModeLight.
	Mode string `json:"mode,omitempty"`
	// Flags is the RandomX flags in effect: the sum of randomx_flags values,
	// without RANDOMX_FLAG_V2.
	Flags int `json:"flags,omitempty"`
	// Seed is the most recently activated seed in hex, or "" if there is none.
	Seed string `json:"seed"`
	// Seeds are all seeds the daemon currently holds, most recently used
	// first. Only reported by a daemon with seed slots.
	Seeds []string `json:"seeds,omitempty"`
	// SeedSlots is how many seeds the daemon holds at once, or 0 if it does
	// not say (it then holds one).
	SeedSlots int `json:"seed_slots,omitempty"`
	// Slots lists every seed slot, in slot order. Unlike Seeds it includes
	// the slots that are empty or being built.
	Slots []SlotInfo `json:"slots,omitempty"`
	// Builds counts the slot builds (seed loads) completed since the daemon
	// started, and LastBuildMs is how long the last one took, in
	// milliseconds.
	Builds      uint64 `json:"builds,omitempty"`
	LastBuildMs uint64 `json:"last_build_ms,omitempty"`
	// QueuedHashes is the number of /hash and /batch requests waiting for a
	// hash worker at the moment of the answer.
	QueuedHashes uint64 `json:"queued_hashes,omitempty"`
	// AbandonedRequests counts the /hash and /batch requests the daemon did
	// not compute, or for a /batch not to the end, because their client had
	// gone away before a hash worker got to them.
	AbandonedRequests uint64 `json:"abandoned_requests,omitempty"`
	Hashes            int    `json:"hashes"`
}

// Supports reports whether a request may select algorithm on this daemon with
// HashAlgorithmWithContext or SetAlgorithm.
func (i *ValidatorInfo) Supports(algorithm string) bool {
	for _, a := range i.Algorithms {
		if a == algorithm {
			return true
		}
	}
	return false
}
