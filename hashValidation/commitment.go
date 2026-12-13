package hashValidation

import (
	"fmt"

	"golang.org/x/crypto/blake2b"
)

// RandomX variant names, as reported in ValidatorInfo.Algorithm.
const (
	// AlgorithmRX0 is RandomX v1, Monero's proof of work since 2019.
	AlgorithmRX0 = "rx/0"
	// AlgorithmRX2 is RandomX v2.
	AlgorithmRX2 = "rx/2"
)

// Commitment returns the RandomX hash commitment for input and its RandomX
// hash, as computed by randomx_calculate_commitment in the reference
// implementation: Blake2b-256 over input followed by the hash.
//
// hash must be the raw HashSize-byte hash, as RXVerifier.HashWithContext
// returns it, not its hex text. Any other length returns ErrInvalidHashLength
// and a zero commitment: a commitment over the wrong bytes looks plausible but
// never matches, which would hide the mistake.
//
// A chain that uses commitments compares this value, not the raw hash, against
// the difficulty. RXVerifier.HashWithContext returns the raw hash, so callers
// validating such a block apply Commitment to its result themselves.
func Commitment(input []byte, hash []byte) ([HashSize]byte, error) {
	var out [HashSize]byte
	if len(hash) != HashSize {
		return out, fmt.Errorf("%w: got %d bytes, want %d", ErrInvalidHashLength, len(hash), HashSize)
	}
	h, err := blake2b.New256(nil)
	if err != nil {
		// Only reachable with an over-long key, and none is passed.
		panic(err)
	}
	h.Write(input)
	h.Write(hash)
	h.Sum(out[:0])
	return out, nil
}
