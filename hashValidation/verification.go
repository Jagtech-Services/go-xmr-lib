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

// ValidatorInfo is the body of GET /info.
type ValidatorInfo struct {
	RandomxService string `json:"randomx_service"`
	// Algorithm is the variant used for requests that do not name one.
	Algorithm string `json:"algorithm"`
	// Algorithms lists the variants a request may select. It is empty for a
	// daemon that serves only Algorithm, such as upstream randomx-service.
	Algorithms []string `json:"algorithms,omitempty"`
	Threads    int      `json:"threads"`
	// Seed is the most recently activated seed in hex, or "" if there is none.
	Seed string `json:"seed"`
	// Seeds are all seeds the daemon currently holds, most recently used
	// first. Only reported by a daemon with seed slots.
	Seeds []string `json:"seeds,omitempty"`
	// SeedSlots is how many seeds the daemon holds at once, or 0 if it does
	// not say (it then holds one).
	SeedSlots int `json:"seed_slots,omitempty"`
	Hashes    int `json:"hashes"`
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
