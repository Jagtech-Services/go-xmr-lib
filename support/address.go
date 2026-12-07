package support

import (
	"bytes"
	"errors"

	"github.com/Jagtech-Services/go-xmr-lib/support/base58"
	"golang.org/x/crypto/sha3"
)

var ErrInvalidChecksum = errors.New("invalid checksum for address")

// ErrInvalidAddressLength is returned for an address that does not decode to
// the length of a standard address or an integrated one.
var ErrInvalidAddressLength = errors.New("invalid length for address")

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

func isValidForNetwork(address string, standard, subaddress, integrated byte) (bool, error) {
	addr, err := decodeAddress(address)
	if err != nil {
		return false, err
	}
	switch addr[0] {
	case standard, subaddress:
		return len(addr) == 1+standardBodyLen, nil
	case integrated:
		return len(addr) == 1+integratedBodyLen, nil
	}
	return false, nil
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
// (false, nil). address is untrusted input and never causes a panic.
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
	return true, nil
}
