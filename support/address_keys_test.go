package support

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"filippo.io/edwards25519"

	"github.com/Jagtech-Services/go-xmr-lib/internal/addrtest"
)

// networkChecks are the per-network validators, by the name
// monero-wallet-rpc gives the network.
var networkChecks = map[string]func(string) (bool, error){
	addrtest.Mainnet:  IsValidMainnet,
	addrtest.Testnet:  IsValidTestnet,
	addrtest.Stagenet: IsValidStagenet,
}

// Neither public key of an address was ever looked at, so the library
// accepted addresses that monerod refuses for a block template and that make
// monero-wallet-rpc refuse a whole transfer. Both keys must now be keys
// Monero accepts (see validKey).
func TestAddressKeysAreValidated(t *testing.T) {
	bad, err := addrtest.BadKeys()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range addrtest.ValidAddresses {
		t.Run(v.Network+" "+v.Kind, func(t *testing.T) {
			// The wallet's own address is valid for its network, and is
			// just not an address of the other two.
			for network, isValid := range networkChecks {
				ok, err := isValid(v.Address)
				if want := network == v.Network; ok != want || err != nil {
					t.Errorf("%s check of a %s address = %v, %v, want %v, nil", network, v.Network, ok, err, want)
				}
			}
			if ok, err := ValidateAddress(v.Address, []byte{v.Prefix}); !ok || err != nil {
				t.Errorf("ValidateAddress = %v, %v, want true, nil", ok, err)
			}

			spend, view, err := addrtest.Keys(v.Address)
			if err != nil {
				t.Fatal(err)
			}
			var paymentID []byte
			if v.Kind == addrtest.Integrated {
				paymentID = addrtest.PaymentID
			}
			// Building the address from its parts gives the wallet's address
			// back, so the addresses built below differ from it in one key
			// only.
			if rebuilt, err := addrtest.Encode(v.Prefix, spend, view, paymentID); err != nil || rebuilt != v.Address {
				t.Fatalf("Encode = %q, %v, want the address itself", rebuilt, err)
			}

			for _, b := range bad {
				for _, c := range []struct {
					which       string
					spend, view []byte
				}{
					{"spend key", b.Key, view},
					{"view key", spend, b.Key},
				} {
					address, err := addrtest.Encode(v.Prefix, c.spend, c.view, paymentID)
					if err != nil {
						t.Fatal(err)
					}
					what := fmt.Sprintf("%s is %s", c.which, b.Name)
					for network, isValid := range networkChecks {
						ok, err := isValid(address)
						if network == v.Network {
							if ok || !errors.Is(err, ErrInvalidAddressKey) {
								t.Errorf("%s: %s check = %v, %v, want false, ErrInvalidAddressKey", what, network, ok, err)
							}
						} else if ok || err != nil {
							// Not this network's prefix: the keys are not
							// looked at.
							t.Errorf("%s: %s check = %v, %v, want false, nil", what, network, ok, err)
						}
					}
					if ok, err := ValidateAddress(address, []byte{v.Prefix}); ok || !errors.Is(err, ErrInvalidAddressKey) {
						t.Errorf("%s: ValidateAddress = %v, %v, want false, ErrInvalidAddressKey", what, ok, err)
					}
					if ok, err := ValidateAddress(address, []byte{v.Prefix + 1}); ok || err != nil {
						t.Errorf("%s: ValidateAddress with another prefix = %v, %v, want false, nil", what, ok, err)
					}
				}
			}
		})
	}
}

// identity reports whether p is the identity point.
func identity(p *edwards25519.Point) bool {
	return p.Equal(edwards25519.NewIdentityPoint()) == 1
}

// smallScalar returns n as a scalar.
func smallScalar(t testing.TB, n byte) *edwards25519.Scalar {
	t.Helper()
	b := make([]byte, 32)
	b[0] = n
	s, err := edwards25519.NewScalar().SetCanonicalBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// torsionFree reports whether p is in the prime-order subgroup, in another
// way than validKey does. Every point is the sum of a point of the
// prime-order subgroup and a point of order 1, 2, 4 or 8. Multiplying by 8
// removes the second, and multiplying by the inverse of 8 modulo ℓ then
// restores the first, so the result is p only if p had no second part.
func torsionFree(t testing.TB, p *edwards25519.Point) bool {
	t.Helper()
	q := new(edwards25519.Point).MultByCofactor(p)
	q.ScalarMult(new(edwards25519.Scalar).Invert(smallScalar(t, 8)), q)
	return q.Equal(p) == 1
}

// acceptable is what validKey has to compute, written from Monero's rules
// with torsionFree for the subgroup check.
func acceptable(t testing.TB, key []byte) bool {
	t.Helper()
	p, err := new(edwards25519.Point).SetBytes(key)
	return err == nil && bytes.Equal(p.Bytes(), key) && !identity(p) && torsionFree(t, p)
}

// The test vectors are what their names say, by a check that shares no code
// with validKey.
func TestBadKeyVectors(t *testing.T) {
	bad, err := addrtest.BadKeys()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		if len(b.Key) != 32 {
			t.Fatalf("%s: %d bytes", b.Name, len(b.Key))
		}
		p, err := new(edwards25519.Point).SetBytes(b.Key)
		canonical := err == nil && bytes.Equal(p.Bytes(), b.Key)
		if canonical != b.CheckKey {
			t.Errorf("%s: canonical encoding of a point = %v, vector says %v", b.Name, canonical, b.CheckKey)
		}
		if acceptable(t, b.Key) {
			t.Errorf("%s: a key Monero accepts is listed as a bad key", b.Name)
		}
		if validKey(b.Key) {
			t.Errorf("%s: validKey accepts it", b.Name)
		}
	}

	t8 := orderEight(t)
	four := new(edwards25519.Point).Add(t8, t8)
	four.Add(four, four)
	if identity(four) || !identity(new(edwards25519.Point).Add(four, four)) {
		t.Errorf("the order of %s is not 8", addrtest.OrderEight)
	}
}

// orderEight returns the point addrtest.OrderEight encodes.
func orderEight(t testing.TB) *edwards25519.Point {
	t.Helper()
	b, err := hex.DecodeString(addrtest.OrderEight)
	if err != nil {
		t.Fatal(err)
	}
	p, err := new(edwards25519.Point).SetBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ℓ-1, the scalar validKey multiplies by, plus one is zero modulo ℓ.
func TestSubgroupOrderConstant(t *testing.T) {
	sum := edwards25519.NewScalar().Add(lMinusOne, smallScalar(t, 1))
	if sum.Equal(edwards25519.NewScalar()) != 1 {
		t.Fatalf("lMinusOne + 1 = %x, want 0", sum.Bytes())
	}
}

// validKey agrees with the independent check on keys of every kind: honest
// keys, the same keys moved out of the prime-order subgroup by each point of
// small order, and arbitrary bytes, about half of which are a point on the
// curve and one in eight of those in the subgroup.
func TestValidKeyMatchesIndependentCheck(t *testing.T) {
	t8 := orderEight(t)
	torsion := []*edwards25519.Point{t8}
	for len(torsion) < 7 {
		torsion = append(torsion, new(edwards25519.Point).Add(torsion[len(torsion)-1], t8))
	}

	rng := rand.New(rand.NewPCG(2, 1702)) // fixed: the same keys on every run
	random := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}

	const honestKeys = 16
	for i := 0; i < honestKeys; i++ {
		s, err := edwards25519.NewScalar().SetUniformBytes(random(64))
		if err != nil {
			t.Fatal(err)
		}
		honest := new(edwards25519.Point).ScalarBaseMult(s)
		if !validKey(honest.Bytes()) || !acceptable(t, honest.Bytes()) {
			t.Fatalf("honest key %x refused", honest.Bytes())
		}
		for n, small := range torsion {
			moved := new(edwards25519.Point).Add(honest, small).Bytes()
			if validKey(moved) || acceptable(t, moved) {
				t.Fatalf("honest key %x plus %d times the point of order 8 accepted", honest.Bytes(), n+1)
			}
		}
	}

	const arbitraryKeys = 512
	accepted := 0
	for i := 0; i < arbitraryKeys; i++ {
		key := random(32)
		got, want := validKey(key), acceptable(t, key)
		if got != want {
			t.Fatalf("validKey(%x) = %v, the independent check says %v", key, got, want)
		}
		if got {
			accepted++
		}
	}
	// About one in sixteen; none at all would mean the comparison above
	// never saw an accepted key.
	if accepted == 0 {
		t.Fatalf("none of %d arbitrary keys was accepted", arbitraryKeys)
	}

	// Every encoding crypto::check_key refuses as not canonical: a y of p
	// to 2^255-1 (p plus 0 to 18), and x = 0 (y = 1 or y = p-1) with the
	// sign bit set.
	var notCanonical [][]byte
	for y := 0; y < 19; y++ {
		for _, top := range []byte{0x7f, 0xff} {
			key := bytes.Repeat([]byte{0xff}, 32)
			key[0] = 0xed + byte(y)
			key[31] = top
			notCanonical = append(notCanonical, key)
		}
	}
	signedZero := make([]byte, 32)
	signedZero[0], signedZero[31] = 1, 0x80
	minusOne := bytes.Repeat([]byte{0xff}, 32)
	minusOne[0] = 0xec
	notCanonical = append(notCanonical, signedZero, minusOne)
	for _, key := range notCanonical {
		if p, err := new(edwards25519.Point).SetBytes(key); err == nil && bytes.Equal(p.Bytes(), key) {
			t.Fatalf("%x is a canonical encoding, the test is wrong", key)
		}
		if validKey(key) {
			t.Fatalf("validKey accepts the non-canonical encoding %x", key)
		}
	}
}
