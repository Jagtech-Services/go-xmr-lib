// Package addrtest holds the Monero address test vectors shared by the tests
// of package support and the integration tests, so that the addresses the
// library is tested with are the ones monero-wallet-rpc is asked about.
package addrtest

import (
	"encoding/hex"
	"fmt"

	"filippo.io/edwards25519"

	"github.com/Jagtech-Services/go-xmr-lib/support/base58"
	"github.com/Jagtech-Services/go-xmr-lib/support/crypto"
)

// Network names, as monero-wallet-rpc's validate_address reports them.
const (
	Mainnet  = "mainnet"
	Testnet  = "testnet"
	Stagenet = "stagenet"
)

// Address kinds.
const (
	Standard   = "standard"
	Subaddress = "subaddress"
	Integrated = "integrated"
)

// Valid is an address made by a Monero wallet.
type Valid struct {
	Network string
	Kind    string
	Prefix  byte
	Address string
}

// PaymentID is the payment ID of the integrated addresses in ValidAddresses.
var PaymentID = []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}

// ValidAddresses were made by monero-wallet-rpc v0.18.5.4 from one new wallet
// per network: its primary address (get_address), a subaddress
// (create_address) and the integrated address for PaymentID
// (make_integrated_address). The wallets were thrown away and nobody holds
// their keys, so never send anything to these addresses.
var ValidAddresses = []Valid{
	{Mainnet, Standard, 18, "48aLcLvuP5phYS4t7WbZgZ334nViPwDJ23Bb2qv1kQ9gQzH5Xhd7PrQ7jMLLr6qzap4sT1ubURvQkfRGCkix1pKyD1SzQAs"},
	{Mainnet, Subaddress, 42, "8391DikWP85fwHJ6Zcpif6RMHGuFpPe7DXdhE9hDpHMD6En13yGUSgpHEXwVCenphE3hxyvAiVkVU2zm9GxnwXRL1QsTqQm"},
	{Mainnet, Integrated, 19, "4JH1d9kPzMLhYS4t7WbZgZ334nViPwDJ23Bb2qv1kQ9gQzH5Xhd7PrQ7jMLLr6qzap4sT1ubURvQkfRGCkix1pKyJjNoX9WzpurU1C3RtR"},
	{Testnet, Standard, 53, "9urkSaz48DPb4hpVyYZm6413GMVpyJ24TfsCXRsRAakAY7vN4zh4BRTUTNU11XvBe84wxywLdYvnJR2TtUjRt3rhEjRneHY"},
	{Testnet, Subaddress, 63, "Bcxq1fLR1jxBUqABFBKfK5csrSzWcuAdwdgMmnEPJ5sth6TR49PJjdrLfXtjUinNQy3AtvLjwkDHD7bpNyYK2fVoVG25mGD"},
	{Testnet, Integrated, 54, "A5ZRTPoYjUub4hpVyYZm6413GMVpyJ24TfsCXRsRAakAY7vN4zh4BRTUTNU11XvBe84wxywLdYvnJR2TtUjRt3rhMEttjFoPwvcU2esvaJ"},
	{Stagenet, Standard, 24, "53pa1roXiisaoj6m5h8KQTHgxHdwGgCp5D6VHZPd5VBNC4cFYbcw818XhU87KCtwEYdtGpTRAMCff2LeqrwmapAF3u2dFXe"},
	{Stagenet, Subaddress, 36, "74MtZmtkubDd1ANKLyE5mSZgmV3cUVb9QX28N46DN2MAJvhArtDFoamQq6Bu9UKsuSiGBBbTzUfb5gH8jr8y3t13AzLU2Sv"},
	{Stagenet, Integrated, 25, "5DXF2fd2KzPaoj6m5h8KQTHgxHdwGgCp5D6VHZPd5VBNC4cFYbcw818XhU87KCtwEYdtGpTRAMCff2LeqrwmapAF5BaKPmC3aExU5F6N84"},
}

// BadKey is 32 bytes that Monero refuses as a public key in an address.
type BadKey struct {
	Name string
	Key  []byte
	// CheckKey says that Key is the canonical encoding of a point on the
	// curve. Monero's crypto::check_key then accepts it, and only the checks
	// added in v0.18.5.3 (not the identity, in the prime-order subgroup)
	// refuse it.
	CheckKey bool
}

// OrderEight is the encoding of a point of order 8, a generator of the
// curve's torsion subgroup.
const OrderEight = "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05"

// BadKeys returns one key for every reason Monero refuses a key. The y
// coordinate is the 255 low bits of the little-endian encoding, and p is
// 2^255-19.
func BadKeys() ([]BadKey, error) {
	t8, err := point(OrderEight)
	if err != nil {
		return nil, err
	}
	// The base point is in the prime-order subgroup; adding a point of small
	// order takes it out of that subgroup without making its order small.
	mixed := new(edwards25519.Point).Add(edwards25519.NewGeneratorPoint(), t8)
	keys := []BadKey{
		{Name: "off the curve (y = 2)", Key: littleEndian(2, 0)},
		{Name: "the identity", Key: littleEndian(1, 0), CheckKey: true},
		{Name: "a point of order 2 (y = -1)", Key: mustHex("ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f"), CheckKey: true},
		{Name: "a point of order 4 (y = 0)", Key: littleEndian(0, 0), CheckKey: true},
		{Name: "a point of order 8", Key: t8.Bytes(), CheckKey: true},
		{Name: "a point of mixed order (the base point plus a point of order 8)", Key: mixed.Bytes(), CheckKey: true},
		{Name: "a point of mixed order (y = 3)", Key: littleEndian(3, 0), CheckKey: true},
		{Name: "the identity, not canonical (y = p+1)", Key: mustHex("eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f")},
		{Name: "the identity, not canonical (x = 0 with the sign bit set)", Key: littleEndian(1, 0x80)},
		{Name: "a point of order 4, not canonical (y = p)", Key: mustHex("edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f")},
	}
	return keys, nil
}

// Encode returns the address with the given network prefix, public keys and,
// unless it is nil, payment ID: the Monero base58 form of those bytes
// followed by the first four bytes of their Keccak-256 hash.
func Encode(prefix byte, spend, view, paymentID []byte) (string, error) {
	if len(spend) != 32 || len(view) != 32 {
		return "", fmt.Errorf("addrtest: keys of %d and %d bytes, want 32", len(spend), len(view))
	}
	raw := append([]byte{prefix}, spend...)
	raw = append(raw, view...)
	raw = append(raw, paymentID...)
	sum := crypto.KeccakOneShot(raw)
	return base58.EncodeToString(append(raw, sum[:4]...))
}

// Keys returns the public spend key and view key of address, which must be
// a standard address, subaddress or integrated address with a one byte
// prefix. It checks nothing else.
func Keys(address string) (spend, view []byte, err error) {
	raw, err := base58.DecodeFromString(address)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) < 65 {
		return nil, nil, fmt.Errorf("addrtest: address decodes to %d bytes, want at least 65", len(raw))
	}
	return raw[1:33], raw[33:65], nil
}

// littleEndian returns the 32 byte encoding of the small number y, with top
// or-ed into its last byte.
func littleEndian(y byte, top byte) []byte {
	b := make([]byte, 32)
	b[0] = y
	b[31] |= top
	return b
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("addrtest: " + err.Error())
	}
	return b
}

func point(encoded string) (*edwards25519.Point, error) {
	p, err := new(edwards25519.Point).SetBytes(mustHex(encoded))
	if err != nil {
		return nil, fmt.Errorf("addrtest: %s is not a point: %w", encoded, err)
	}
	return p, nil
}
