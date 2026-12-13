package support

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Jagtech-Services/go-xmr-lib/support/serialization"
)

// v17Template builds a block template laid out the way Monero's fcmp++-stage
// code (seraphis-migration/monero, the v17 hard fork that also brings
// RandomX v2) serializes one, with the two v17 changes switchable so a test
// can show that each alone is refused:
//
//   - carrot: the miner output is txout_to_carrot_v1, variant tag 0x01:
//     a 32-byte one-time key, a 3-byte view tag and a 16-byte encrypted janus
//     anchor (cryptonote_basic.h, carrot_core/core_types.h). Otherwise it is
//     the v16 txout_to_tagged_key.
//   - fcmp: fcmp_pp_n_tree_layers (one byte) and fcmp_pp_tree_root (32
//     bytes) follow tx_hashes, as block's serializer writes them for
//     major_version >= HF_VERSION_FCMP_PLUS_PLUS.
//
// With neither, the result is an ordinary v1-v16 layout.
func v17Template(major byte, carrot, fcmp bool, txCount int) []byte {
	var s []byte
	s = append(s, major, major)
	s = serialization.WriteUint(s, 1800000000)
	s = append(s, bytes.Repeat([]byte{0xaa}, 32)...)
	s = append(s, 0, 0, 0, 0)                  // nonce
	s = append(s, 2)                           // tx version
	s = serialization.WriteUint(s, 3700000+60) // unlock time
	s = append(s, 1, 0xff)                     // one coinbase input
	s = serialization.WriteUint(s, 3700000)    // height
	s = append(s, 1)                           // one output
	s = serialization.WriteUint(s, 600000000000)
	if carrot {
		s = append(s, 0x01)                              // txout_to_carrot_v1
		s = append(s, bytes.Repeat([]byte{0xbb}, 32)...) // one-time key
		s = append(s, 1, 2, 3)                           // 3-byte view tag
		s = append(s, bytes.Repeat([]byte{0xdd}, 16)...) // encrypted janus anchor
	} else {
		s = append(s, txOutToTaggedKey)
		s = append(s, bytes.Repeat([]byte{0xbb}, 32)...)
		s = append(s, 7) // 1-byte view tag
	}
	extra := append([]byte{1}, bytes.Repeat([]byte{0xcc}, 32)...)
	extra = append(extra, 2, 8)
	extra = append(extra, make([]byte, 8)...)
	s = serialization.WriteUint(s, uint64(len(extra)))
	s = append(s, extra...)
	s = append(s, 0) // RingCT type null
	s = serialization.WriteUint(s, uint64(txCount))
	for i := 0; i < txCount; i++ {
		s = append(s, bytes.Repeat([]byte{byte(0x10 + i)}, 32)...)
	}
	if fcmp {
		s = append(s, 5)                                 // fcmp_pp_n_tree_layers
		s = append(s, bytes.Repeat([]byte{0xee}, 32)...) // fcmp_pp_tree_root
	}
	return s
}

// The parser implements the v1-v16 layout and must refuse a v17 (FCMP++ /
// Carrot) template rather than parse it into a block whose hashing blob and
// ID would be wrong: v17 adds the tree layers and root to the content-hash
// tree, so a v16-style GetBlockHashingBlob would hand miners the wrong work.
//
// There is deliberately no check on major_version. The block serializer
// writes the tree fields for every major_version >= 17, and fcmp++-stage
// builds the miner output as a Carrot output; either one alone is enough for
// the layout checks to refuse the template, so the refusal does not depend on
// a version number.
func TestV17TemplateIsUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name        string
		carrot      bool
		fcmp        bool
		txCount     int
		wantRefused bool
	}{
		{"v17 as fcmp++-stage writes it", true, true, 2, true},
		{"v17 with no transactions", true, true, 0, true},
		{"Carrot output only", true, false, 2, true},
		{"tree fields only", false, true, 2, true},
		{"tree fields only, no transactions", false, true, 0, true},
		{"neither (control: the builder is otherwise valid)", false, false, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, major := range []byte{16, 17} {
				raw := v17Template(major, tc.carrot, tc.fcmp, tc.txCount)
				b, err := ParseBlockFromTemplateBlob(hex.EncodeToString(raw))
				if !tc.wantRefused {
					if err != nil {
						t.Fatalf("major %d: %v", major, err)
					}
					if !bytes.Equal(b.GetBlob(), raw) {
						t.Fatalf("major %d: control blob does not round-trip", major)
					}
					continue
				}
				if !errors.Is(err, ErrUnsupportedBlock) {
					t.Fatalf("major %d: err = %v, want ErrUnsupportedBlock", major, err)
				}
			}
		})
	}
}
