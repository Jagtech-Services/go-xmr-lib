package support

import (
	"bytes"
	"encoding/hex"
	"errors"

	"filippo.io/edwards25519"
	"github.com/Jagtech-Services/go-xmr-lib/support/base58"
	"golang.org/x/crypto/sha3"
)

var ErrInvalidChecksum = errors.New("invalid checksum for address")

// ErrInvalidAddressLength is returned for an address that does not decode to
// the length of a standard address or an integrated one.
var ErrInvalidAddressLength = errors.New("invalid length for address")

// ErrInvalidAddressKey is returned for an address whose public spend key or
// public view key is not one Monero accepts: 32 bytes that are not the
// canonical encoding of a point on the curve, the identity point, or a point
// outside the prime-order subgroup. monerod and monero-wallet-rpc refuse such
// an address (the first kind in every version, the other two from v0.18.5.3),
// so nothing can be mined or paid to it.
var ErrInvalidAddressKey = errors.New("invalid public key in address")

// Address prefixes from Monero's cryptonote_config.h. Each is a varint; all of
// these fit in one byte.
const (
	MainnetStandardPrefix   = 18
	MainnetIntegratedPrefix = 19
	MainnetSubaddressPrefix = 42

	TestnetStandardPrefix   = 53
	TestnetIntegratedPrefix = 54
	TestnetSubaddressPrefix = 63

	StagenetStandardPrefix   = 24
	StagenetIntegratedPrefix = 25
	StagenetSubaddressPrefix = 36
)

// Decoded sizes, excluding the network prefix: two 32 byte public keys and a
// 4 byte checksum, plus an 8 byte payment ID for an integrated address.
const (
	standardBodyLen   = 32 + 32 + 4
	integratedBodyLen = standardBodyLen + 8
)

// IsValidMainnet reports whether address is a mainnet standard address,
// subaddress or integrated address.
//
// Like IsValidTestnet and IsValidStagenet, it returns (false, nil) for a
// well-formed address of another network or of another length than its prefix
// calls for, an error for input that is not Monero base58, is too short or
// has a bad checksum, and (false, ErrInvalidAddressKey) for an address of
// this network whose spend or view key Monero refuses.
func IsValidMainnet(address string) (bool, error) {
	return isValidForNetwork(address, MainnetStandardPrefix, MainnetSubaddressPrefix, MainnetIntegratedPrefix)
}

// IsValidTestnet reports whether address is a testnet standard address,
// subaddress or integrated address.
func IsValidTestnet(address string) (bool, error) {
	return isValidForNetwork(address, TestnetStandardPrefix, TestnetSubaddressPrefix, TestnetIntegratedPrefix)
}

// IsValidStagenet reports whether address is a stagenet standard address,
// subaddress or integrated address.
func IsValidStagenet(address string) (bool, error) {
	return isValidForNetwork(address, StagenetStandardPrefix, StagenetSubaddressPrefix, StagenetIntegratedPrefix)
}

// isValidForNetwork reports whether address carries one of the three
// prefixes, the length that goes with it and two public keys Monero accepts.
// An address for another network, or of the wrong length for its prefix, is
// (false, nil), whatever its keys; one that matches but holds a key Monero
// refuses is (false, ErrInvalidAddressKey).
func isValidForNetwork(address string, standard, subaddress, integrated byte) (bool, error) {
	addr, err := decodeAddress(address)
	if err != nil {
		return false, err
	}
	var matches bool
	switch addr[0] {
	case standard, subaddress:
		matches = len(addr) == 1+standardBodyLen
	case integrated:
		matches = len(addr) == 1+integratedBodyLen
	}
	if !matches {
		return false, nil
	}
	if !validKeys(addr[1:]) {
		return false, ErrInvalidAddressKey
	}
	return true, nil
}

// validKeys reports whether body, an address without its prefix, starts with
// a public spend key and a public view key that Monero accepts. body must
// hold at least those 64 bytes.
func validKeys(body []byte) bool {
	return validKey(body[:32]) && validKey(body[32:64])
}

// lMinusOne is ℓ-1 as a scalar, where ℓ is the order of the prime-order
// subgroup of the curve (rct::L in Monero's ringct/rctOps.h, whose first byte
// is 0xed). ℓ itself is not a canonical scalar, so [ℓ]P = O is checked as
// [ℓ-1]P = -P.
var lMinusOne = func() *edwards25519.Scalar {
	b, err := hex.DecodeString("ecd3f55c1a631258d69cf7a2def9de1400000000000000000000000000000010")
	if err != nil {
		panic("support: ℓ-1 is not hex: " + err.Error())
	}
	s, err := edwards25519.NewScalar().SetCanonicalBytes(b)
	if err != nil {
		panic("support: ℓ-1 is not a canonical scalar: " + err.Error())
	}
	return s
}()

// validKey reports whether key, 32 bytes, is a public key Monero accepts in
// an address.
//
// Every Monero version requires crypto::check_key: key must be the canonical
// encoding of a point on the curve (ge_frombytes_vartime succeeds). From
// v0.18.5.3, cryptonote::check_address also refuses the identity point and
// every point outside the prime-order subgroup, that is with [ℓ]P != O. This
// applies all three rules, so it accepts exactly the keys every version
// accepts. The keys a wallet derives are multiples of prime-order generators
// and pass.
//
// The work is two scalar multiplications per address, in variable time: an
// address is public.
func validKey(key []byte) bool {
	p, err := new(edwards25519.Point).SetBytes(key)
	if err != nil {
		return false // no point on the curve has this y
	}
	// SetBytes also takes the encodings check_key refuses: a y of 2^255-19
	// or more, and x = 0 with the sign bit set. Those do not encode back to
	// themselves. (Each of them happens to stand for the identity or for a
	// point outside the prime-order subgroup, which the checks below refuse
	// anyway; this keeps check_key's rule explicit.)
	if !bytes.Equal(p.Bytes(), key) {
		return false
	}
	if p.Equal(edwards25519.NewIdentityPoint()) == 1 {
		return false
	}
	lp := new(edwards25519.Point).VarTimeDoubleScalarBaseMult(lMinusOne, p, edwards25519.NewScalar())
	return lp.Equal(new(edwards25519.Point).Negate(p)) == 1
}

// decodeAddress base58-decodes address and checks its length and checksum. The
// result is at least 1+standardBodyLen bytes long.
func decodeAddress(address string) ([]byte, error) {
	addr, err := base58.DecodeFromString(address)
	if err != nil {
		return nil, err
	}
	if len(addr) < 1+standardBodyLen {
		return nil, ErrInvalidAddressLength
	}
	keccak := sha3.NewLegacyKeccak256()
	keccak.Write(addr[:len(addr)-4])
	if !bytes.Equal(keccak.Sum(nil)[:4], addr[len(addr)-4:]) {
		return nil, ErrInvalidChecksum
	}
	return addr, nil
}

// ValidateAddress reports whether address is well formed and carries the
// network prefix tag, given as the bytes of its varint encoding.
//
// It returns an error for input that is not an address at all: not Monero
// base58, the wrong length for a standard or integrated address with that
// prefix, or a bad checksum. A well-formed address with a different prefix is
// (false, nil). An address with that prefix whose spend or view key Monero
// refuses (see ErrInvalidAddressKey) is (false, ErrInvalidAddressKey).
// address is untrusted input and never causes a panic.
func ValidateAddress(address string, tag []byte) (bool, error) {
	addr, err := decodeAddress(address)
	if err != nil {
		return false, err
	}
	if len(tag) == 0 || !bytes.HasPrefix(addr, tag) {
		return false, nil
	}
	if n := len(addr) - len(tag); n != standardBodyLen && n != integratedBodyLen {
		return false, ErrInvalidAddressLength
	}
	if !validKeys(addr[len(tag):]) {
		return false, ErrInvalidAddressKey
	}
	return true, nil
}
