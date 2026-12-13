package hashValidation

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

// Commitment takes the raw 32-byte hash only. The likeliest mistakes, the
// hash's hex text and a nil hash left by an ignored error, used to produce a
// plausible commitment that never matched.
func TestCommitmentRejectsWrongHashLength(t *testing.T) {
	raw, _ := hex.DecodeString(referenceVectors[0].rx2)
	input := []byte(referenceVectors[0].input)
	for _, tc := range []struct {
		name string
		hash []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"31 bytes", raw[:31]},
		{"33 bytes", append(bytes.Clone(raw), 0)},
		{"hex text", []byte(referenceVectors[0].rx2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Commitment(input, tc.hash)
			if !errors.Is(err, ErrInvalidHashLength) {
				t.Fatalf("err = %v, want ErrInvalidHashLength", err)
			}
			if got != ([HashSize]byte{}) {
				t.Fatalf("commitment = %x with an error, want zero", got)
			}
		})
	}
	if _, err := Commitment(nil, raw); err != nil {
		t.Fatalf("empty input with a 32-byte hash: %v", err)
	}
}
