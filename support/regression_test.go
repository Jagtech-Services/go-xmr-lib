package support

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Jagtech-Services/go-xmr-lib/internal/addrtest"
	"github.com/Jagtech-Services/go-xmr-lib/support/base58"
	"github.com/Jagtech-Services/go-xmr-lib/support/crypto"
	"github.com/Jagtech-Services/go-xmr-lib/support/serialization"
)

var allFixtures = map[string]string{
	"onlyMiner":   onlyMinerBlockTemplate,
	"minerTX2":    minerTXBlockTemplate2,
	"offset":      offsetData,
	"preTari":     preTariBlockTemplate,
	"tari":        tariBlockTemplate,
	"real3771826": realBlockHeight3771826,
	"real3772023": realBlockHeight3772023,
}

// Every fixture, including two real mainnet blocks, must parse without error
// and serialize back to exactly the bytes it came from.
func TestFixturesRoundTrip(t *testing.T) {
	for name, fixture := range allFixtures {
		b, err := ParseBlockFromTemplateBlob(fixture)
		if err != nil {
			t.Errorf("%s: parse: %v", name, err)
			continue
		}
		if got := hex.EncodeToString(b.GetBlob()); got != fixture {
			t.Errorf("%s: blob does not round-trip", name)
		}
	}
}

// syntheticTemplate builds a v16-style template with txCount transaction
// hashes and reserve bytes of extra nonce.
func syntheticTemplate(txCount, reserve int, withNonce bool) []byte {
	var s []byte
	s = append(s, 16, 16)
	s = serialization.WriteUint(s, 1700000000)
	s = append(s, bytes.Repeat([]byte{0xaa}, 32)...)
	s = append(s, 1, 2, 3, 4) // nonce
	s = append(s, 2, 60)      // tx version, unlock time
	s = append(s, 1, 0xff)    // one coinbase input
	s = serialization.WriteUint(s, 3000000)
	s = append(s, 1) // one output
	s = serialization.WriteUint(s, 600000000000)
	s = append(s, 3)
	s = append(s, bytes.Repeat([]byte{0xbb}, 32)...)
	s = append(s, 0x7) // view tag
	extra := append([]byte{1}, bytes.Repeat([]byte{0xcc}, 32)...)
	if withNonce {
		extra = append(extra, 2)
		extra = serialization.WriteUint(extra, uint64(reserve))
		extra = append(extra, bytes.Repeat([]byte{0x5a}, reserve)...)
	}
	s = serialization.WriteUint(s, uint64(len(extra)))
	s = append(s, extra...)
	s = append(s, 0) // RingCT type
	s = serialization.WriteUint(s, uint64(txCount))
	for i := 0; i < txCount; i++ {
		s = append(s, bytes.Repeat([]byte{byte(i)}, 32)...)
	}
	return s
}

// The transaction count was written as a single byte, so a block with 128 or
// more transactions hashed correctly and then serialized to a corrupt blob.
// The extra nonce length was read as a single byte, so reserve_size >= 128
// shifted the nonce.
func TestRoundTripAcrossVarintBoundaries(t *testing.T) {
	cases := []struct {
		txCount, reserve int
		withNonce        bool
	}{
		{0, 60, true}, {127, 60, true}, {128, 60, true}, {300, 60, true}, {20000, 60, true},
		{5, 0, true}, {5, 127, true}, {5, 128, true}, {5, 200, true}, {5, 255, true},
		{5, 0, false}, // reserve_size 0: monerod writes no nonce field at all
	}
	for _, c := range cases {
		raw := syntheticTemplate(c.txCount, c.reserve, c.withNonce)
		b, err := ParseBlockFromTemplateBlob(hex.EncodeToString(raw))
		if err != nil {
			t.Errorf("%+v: parse: %v", c, err)
			continue
		}
		if len(b.TxnHashes) != c.txCount || len(b.MinerTxn.Extra.Nonce) != c.reserve {
			t.Errorf("%+v: parsed %d hashes and a %d byte nonce", c, len(b.TxnHashes), len(b.MinerTxn.Extra.Nonce))
		}
		if !bytes.Equal(b.GetBlob(), raw) {
			t.Errorf("%+v: blob does not round-trip", c)
		}
		// The hashing blob must carry the same count as the block blob.
		hb, _ := GetBlockHashingBlob(b)
		n, _, err := serialization.ReadUint(hb[43+32:])
		if err != nil || n != uint64(c.txCount+1) {
			t.Errorf("%+v: hashing blob count = %d, %v", c, n, err)
		}
	}
}

func TestUpdatedNonceSurvivesRoundTrip(t *testing.T) {
	raw := syntheticTemplate(3, 200, true)
	b, err := ParseBlockFromTemplateBlob(hex.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	in := []byte{9, 8, 7, 6, 5}
	spare := append(in[:5:5], 0xee) // would be clobbered by an in-place append
	if err := b.MinerTxn.Extra.UpdateNonce(in); err != nil {
		t.Fatal(err)
	}
	if spare[5] != 0xee {
		t.Fatal("UpdateNonce wrote into the caller's buffer")
	}
	in[0] = 0 // caller reuses its buffer
	out := b.GetBlob()
	if len(out) != len(raw) {
		t.Fatalf("blob length changed from %d to %d", len(raw), len(out))
	}
	b2, err := ParseBlockFromTemplateBlob(hex.EncodeToString(out))
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte{9, 8, 7, 6, 5}, make([]byte, 195)...)
	if !bytes.Equal(b2.MinerTxn.Extra.Nonce, want) {
		t.Fatalf("nonce after round-trip = %x", b2.MinerTxn.Extra.Nonce)
	}
}

// Every proper prefix of a valid template used to panic somewhere.
func TestTruncatedTemplateReturnsError(t *testing.T) {
	for name, fixture := range allFixtures {
		raw, _ := hex.DecodeString(fixture)
		for i := 0; i < len(raw); i++ {
			if _, err := ParseBlockFromTemplateBlob(hex.EncodeToString(raw[:i])); err == nil {
				t.Fatalf("%s truncated to %d of %d bytes parsed without error", name, i, len(raw))
			}
		}
	}
}

func TestUnsupportedLayoutsAreRejected(t *testing.T) {
	base := syntheticTemplate(1, 8, true)
	mutate := func(off int, v byte) string {
		c := bytes.Clone(base)
		c[off] = v
		return hex.EncodeToString(c)
	}
	// Offsets into syntheticTemplate: 2 version bytes + 5 timestamp + 32 + 4.
	const txStart = 43
	cases := map[string]string{
		"two inputs":         mutate(txStart+2, 2),
		"non-coinbase input": mutate(txStart+3, 0x02),
		"unknown output":     mutate(txStart+15, 0x04),
		"trailing bytes":     hex.EncodeToString(append(bytes.Clone(base), 0)),
		"huge hash count":    hex.EncodeToString(append(bytes.Clone(base[:len(base)-33]), 0xff, 0xff, 0xff, 0xff, 0x0f)),
	}
	for name, blob := range cases {
		_, err := ParseBlockFromTemplateBlob(blob)
		if !errors.Is(err, ErrUnsupportedBlock) && !errors.Is(err, ErrBlobTruncated) {
			t.Errorf("%s: err = %v, want ErrUnsupportedBlock or ErrBlobTruncated", name, err)
		}
	}
}

func TestTreeHashEmpty(t *testing.T) {
	if got := crypto.TreeHash(nil); got != ([32]byte{}) {
		t.Fatalf("TreeHash(nil) = %x, want the zero hash", got)
	}
}

func FuzzParseBlockFromTemplateBlob(f *testing.F) {
	for _, fixture := range allFixtures {
		raw, _ := hex.DecodeString(fixture)
		f.Add(raw)
	}
	f.Add(syntheticTemplate(130, 200, true))
	f.Fuzz(func(t *testing.T, raw []byte) {
		b, err := ParseBlockFromTemplateBlob(hex.EncodeToString(raw))
		if err != nil {
			return
		}
		// Anything accepted must be usable and must reparse to itself.
		if _, err := GetBlockID(b); err != nil {
			t.Fatalf("GetBlockID: %v", err)
		}
		out := b.GetBlob()
		b2, err := ParseBlockFromTemplateBlob(hex.EncodeToString(out))
		if err != nil {
			t.Fatalf("reparse of own output failed: %v", err)
		}
		if !bytes.Equal(b2.GetBlob(), out) {
			t.Fatal("serialization is not stable")
		}
	})
}

const (
	mainAddr = "491JTRtHaWdYLfgEkkkWgV6tmURjx8W2nRcZ1QUJ9mYSEmqzg5CDfTZCQquNcheYuwDphLbYw8HjYhes9dKtsVBS7aPb6LC"
	subAddr  = "87i7kA61fNvMboXiYWHVygPAggKJPETFqLXXcdH4mQTrECvrTxZMtt6e6owj1k8jUVjNR11eBuBMWHFBtxAwEVcm9dcSUxr"
)

// makeAddr builds a checksummed address with the given prefix and body
// length. The body starts with the two public keys of mainAddr, as far as
// they fit, so that an address with a known prefix and the right length is
// one Monero accepts.
func makeAddr(t testing.TB, prefix byte, bodyLen int) string {
	t.Helper()
	spend, view, err := addrtest.Keys(mainAddr)
	if err != nil {
		t.Fatal(err)
	}
	body := append(append(bytes.Clone(spend), view...), bytes.Repeat([]byte{0x42}, bodyLen)...)
	raw := append([]byte{prefix}, body[:bodyLen-4]...)
	sum := crypto.KeccakOneShot(raw)
	s, err := base58.EncodeToString(append(raw, sum[:4]...))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAddressValidationNeverPanics(t *testing.T) {
	for _, a := range []string{"", "1", "11", "44", "111", "1111111", mainAddr[:50], makeAddr(t, 18, 5)} {
		for _, f := range []func(string) (bool, error){IsValidMainnet, IsValidTestnet, IsValidStagenet} {
			if ok, _ := f(a); ok {
				t.Errorf("%q accepted", a)
			}
		}
		if ok, _ := ValidateAddress(a, []byte{0x12}); ok {
			t.Errorf("ValidateAddress(%q) accepted", a)
		}
		if ok, _ := ValidateAddress(a, nil); ok {
			t.Errorf("ValidateAddress(%q, nil) accepted", a)
		}
	}
}

func TestNetworkPrefixes(t *testing.T) {
	type check struct {
		prefix               byte
		bodyLen              int
		main, test, stagenet bool
	}
	cases := []check{
		{18, 68, true, false, false}, {42, 68, true, false, false}, {19, 76, true, false, false},
		{53, 68, false, true, false}, {63, 68, false, true, false}, {54, 76, false, true, false},
		{24, 68, false, false, true}, {36, 68, false, false, true}, {25, 76, false, false, true},
		{17, 68, false, false, false}, // not a Monero prefix
		{18, 76, false, false, false}, // standard prefix, integrated length
		{19, 68, false, false, false}, // integrated prefix, standard length
		{18, 100, false, false, false},
	}
	for _, c := range cases {
		a := makeAddr(t, c.prefix, c.bodyLen)
		if ok, err := IsValidMainnet(a); ok != c.main || err != nil {
			t.Errorf("prefix %d len %d: mainnet = %v, %v", c.prefix, c.bodyLen, ok, err)
		}
		if ok, err := IsValidTestnet(a); ok != c.test || err != nil {
			t.Errorf("prefix %d len %d: testnet = %v, %v", c.prefix, c.bodyLen, ok, err)
		}
		if ok, err := IsValidStagenet(a); ok != c.stagenet || err != nil {
			t.Errorf("prefix %d len %d: stagenet = %v, %v", c.prefix, c.bodyLen, ok, err)
		}
	}
	for _, a := range []string{mainAddr, subAddr} {
		if ok, err := IsValidMainnet(a); !ok || err != nil {
			t.Errorf("real mainnet address rejected: %v, %v", ok, err)
		}
	}
	if _, err := ValidateAddress(makeAddr(t, 18, 100), []byte{18}); !errors.Is(err, ErrInvalidAddressLength) {
		t.Errorf("over-long address: err = %v, want ErrInvalidAddressLength", err)
	}
}

func FuzzValidateAddress(f *testing.F) {
	for _, a := range []string{"", "11", "44", mainAddr, subAddr} {
		f.Add(a, []byte{0x12})
	}
	for _, v := range addrtest.ValidAddresses {
		f.Add(v.Address, []byte{v.Prefix})
	}
	bad, err := addrtest.BadKeys()
	if err != nil {
		f.Fatal(err)
	}
	spend, view, err := addrtest.Keys(mainAddr)
	if err != nil {
		f.Fatal(err)
	}
	for _, b := range bad {
		for _, keys := range [][2][]byte{{b.Key, view}, {spend, b.Key}} {
			a, err := addrtest.Encode(MainnetStandardPrefix, keys[0], keys[1], nil)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(a, []byte{MainnetStandardPrefix})
		}
	}
	f.Fuzz(func(t *testing.T, address string, tag []byte) {
		// Nothing panics, an accepted address comes without an error, and
		// both of its keys are keys Monero accepts.
		accepted := func(what string, ok bool, err error, prefixLen int) {
			if !ok {
				return
			}
			if err != nil {
				t.Fatalf("%s accepted %q with error %v", what, address, err)
			}
			raw, err := base58.DecodeFromString(address)
			if err != nil || len(raw) < prefixLen+64 {
				t.Fatalf("%s accepted %q, which does not decode to a prefix and two keys (%d bytes, %v)", what, address, len(raw), err)
			}
			if spend, view := raw[prefixLen:prefixLen+32], raw[prefixLen+32:prefixLen+64]; !acceptable(t, spend) || !acceptable(t, view) {
				t.Fatalf("%s accepted %q with spend key %x and view key %x", what, address, spend, view)
			}
		}
		ok, err := ValidateAddress(address, tag)
		accepted("ValidateAddress", ok, err, len(tag))
		ok, err = IsValidMainnet(address)
		accepted("IsValidMainnet", ok, err, 1)
		ok, err = IsValidTestnet(address)
		accepted("IsValidTestnet", ok, err, 1)
		ok, err = IsValidStagenet(address)
		accepted("IsValidStagenet", ok, err, 1)
	})
}
