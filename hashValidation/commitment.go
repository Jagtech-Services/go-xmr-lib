package hashValidation

import "golang.org/x/crypto/blake2b"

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
// A chain that uses commitments compares this value, not the raw hash, against
// the difficulty. RXVerifier.HashWithContext returns the raw hash, so callers
// validating such a block apply Commitment to its result themselves.
func Commitment(input []byte, hash []byte) [HashSize]byte {
	var out [HashSize]byte
	h, err := blake2b.New256(nil)
	if err != nil {
		// Only reachable with an over-long key, and none is passed.
		panic(err)
	}
	h.Write(input)
	h.Write(hash)
	h.Sum(out[:0])
	return out
}
