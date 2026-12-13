package support

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/Jagtech-Services/go-xmr-lib/support/crypto"
	"github.com/Jagtech-Services/go-xmr-lib/support/serialization"
)

// Things to be implemented
// 1. convert_blob -> Converts a block template blob that's been modified into a hashable object
// 1.1 parse_and_validate_block_from_blob -> Created a Block struct from a blob of data provided by the Get Block Template RPC call, that is then modified to suit usages
// 1.2 get_block_hashing_blob -> Converts the blob into a block hashing blob

// ErrBlobTruncated is returned (wrapped) when a block blob ends before the
// structure it describes does.
var ErrBlobTruncated = errors.New("block blob is truncated")

// ErrUnsupportedBlock is returned (wrapped) when a block blob is well formed
// as far as it can be read but uses a layout this package cannot round-trip:
// a miner transaction that is not a single coinbase input, an output type
// other than txout_to_key / txout_to_tagged_key, a non-zero RingCT type, or
// bytes left over after the transaction hashes. Refusing these is deliberate:
// guessing at them produces a block the daemon rejects. A Monero v17 (FCMP++
// and Carrot) template is one of them; see ParseBlockFromTemplateBlob.
var ErrUnsupportedBlock = errors.New("block blob uses an unsupported layout")

// Output-type tags of the miner transaction outputs this package understands.
const (
	txOutToKey       = 0x02
	txOutToTaggedKey = 0x03
)

// blobReader is a bounds-checked cursor over a block blob.
type blobReader struct{ b []byte }

func (r *blobReader) varint(what string) (uint64, error) {
	val, rest, err := serialization.ReadUint(r.b)
	if err != nil {
		return 0, fmt.Errorf("%w: reading %s: %v", ErrBlobTruncated, what, err)
	}
	r.b = rest
	return val, nil
}

func (r *blobReader) take(n uint64, what string) ([]byte, error) {
	if n > uint64(len(r.b)) {
		return nil, fmt.Errorf("%w: reading %s: need %d bytes, have %d", ErrBlobTruncated, what, n, len(r.b))
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out, nil
}

func (r *blobReader) byte(what string) (byte, error) {
	b, err := r.take(1, what)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

/*
ParseBlockFromTemplateBlob

Given a block template from the daemon, this will parse it into a usable Block object for handling data properly in go structs.

The blob is untrusted input: every read is bounds checked and a malformed or
truncated blob returns an error wrapping ErrBlobTruncated, never a panic. A
blob whose layout this package cannot reproduce byte for byte returns an error
wrapping ErrUnsupportedBlock.

It implements Monero's block layout for major versions 1 to 16. Version 17
(FCMP++ and Carrot, the hard fork that also brings RandomX v2) is not
supported yet: its miner output is a Carrot output (tag 0x01) and its blocks
end with the FCMP++ tree layer count and tree root after the transaction
hashes, and either one makes this function return ErrUnsupportedBlock. The
major version itself is not checked.
*/
func ParseBlockFromTemplateBlob(blob string) (serialization.Block, error) {
	var b serialization.Block
	raw, err := hex.DecodeString(blob)
	if err != nil {
		return b, err
	}
	r := &blobReader{b: raw}

	// Block header: major and minor version (uint8 as varints), timestamp,
	// previous block ID, nonce.
	val, err := r.varint("major version")
	if err != nil {
		return b, err
	}
	if val > 0xff {
		return b, fmt.Errorf("%w: major version %d does not fit in a byte", ErrUnsupportedBlock, val)
	}
	b.MajorVersion = uint8(val)

	if val, err = r.varint("minor version"); err != nil {
		return b, err
	}
	if val > 0xff {
		return b, fmt.Errorf("%w: minor version %d does not fit in a byte", ErrUnsupportedBlock, val)
	}
	b.MinorVersion = uint8(val)

	if b.Timestamp, err = r.varint("timestamp"); err != nil {
		return b, err
	}

	prev, err := r.take(32, "previous block ID")
	if err != nil {
		return b, err
	}
	copy(b.PreviousID[:], prev)

	nonce, err := r.take(4, "nonce")
	if err != nil {
		return b, err
	}
	// See serialization.BlockHeader.Nonce for why this is big-endian.
	b.Nonce = binary.BigEndian.Uint32(nonce)

	// Miner transaction prefix.
	var t serialization.Transaction
	if t.Version, err = r.varint("miner tx version"); err != nil {
		return b, err
	}
	if t.UnlockTime, err = r.varint("miner tx unlock time"); err != nil {
		return b, err
	}

	// Inputs: a miner transaction has exactly one, of the coinbase type.
	if val, err = r.varint("miner tx input count"); err != nil {
		return b, err
	}
	if val != 1 {
		return b, fmt.Errorf("%w: miner tx has %d inputs, want 1", ErrUnsupportedBlock, val)
	}
	inType, err := r.byte("miner tx input type")
	if err != nil {
		return b, err
	}
	if inType != 0xff {
		return b, fmt.Errorf("%w: miner tx input type 0x%02x, want 0xff", ErrUnsupportedBlock, inType)
	}
	var ti serialization.TransactionIn
	if ti.Genesis.Height, err = r.varint("miner tx height"); err != nil {
		return b, err
	}
	ti.Genesis.Used = true
	t.TransactionsIn = append(t.TransactionsIn, ti)

	// Outputs.
	outCount, err := r.varint("miner tx output count")
	if err != nil {
		return b, err
	}
	// Every output is at least 34 bytes, which bounds the count by what is
	// left and keeps a hostile count from driving a huge allocation.
	if outCount > uint64(len(r.b))/34 {
		return b, fmt.Errorf("%w: miner tx claims %d outputs", ErrBlobTruncated, outCount)
	}
	for ; outCount > 0; outCount-- {
		var to serialization.TransactionOut
		if to.Amount, err = r.varint("miner tx output amount"); err != nil {
			return b, err
		}
		outType, err := r.byte("miner tx output type")
		if err != nil {
			return b, err
		}
		if outType != txOutToKey && outType != txOutToTaggedKey {
			return b, fmt.Errorf("%w: miner tx output type 0x%02x", ErrUnsupportedBlock, outType)
		}
		to.Key.Version[0] = outType
		key, err := r.take(32, "miner tx output key")
		if err != nil {
			return b, err
		}
		copy(to.Key.PublicKey[:], key)
		if outType == txOutToTaggedKey {
			if to.Key.TaggedKey[0], err = r.byte("miner tx output view tag"); err != nil {
				return b, err
			}
		}
		to.Key.Used = true
		t.TransactionsOut = append(t.TransactionsOut, to)
	}

	// tx_extra.
	if val, err = r.varint("tx_extra length"); err != nil {
		return b, err
	}
	extra, err := r.take(val, "tx_extra")
	if err != nil {
		return b, err
	}
	if t.Extra, err = serialization.ConstructTXExtra(extra); err != nil {
		return b, err
	}

	// RingCT type, which is 0 (null) for a miner transaction.
	rctType, err := r.byte("miner tx RingCT type")
	if err != nil {
		return b, err
	}
	if rctType != 0 {
		return b, fmt.Errorf("%w: miner tx RingCT type %d, want 0", ErrUnsupportedBlock, rctType)
	}
	b.MinerTxn = t

	// Transaction hashes.
	if val, err = r.varint("transaction hash count"); err != nil {
		return b, err
	}
	if val > uint64(len(r.b))/32 {
		return b, fmt.Errorf("%w: block claims %d transaction hashes, have room for %d", ErrBlobTruncated, val, len(r.b)/32)
	}
	if val > 0 {
		b.TxnHashes = make([][32]byte, val)
		for i := range b.TxnHashes {
			copy(b.TxnHashes[i][:], r.b[:32])
			r.b = r.b[32:]
		}
	}
	if len(r.b) != 0 {
		return b, fmt.Errorf("%w: %d bytes left over after the transaction hashes", ErrUnsupportedBlock, len(r.b))
	}

	return b, nil
}

/*
GetBlockHashingBlob

Given a block object from the serialization library, it will convert the header of the object into a miner-hashable object.

It implements get_block_hashing_blob for major versions 1 to 16, where the
transaction tree holds the miner transaction hash followed by the transaction
hashes. Version 17 (FCMP++ and Carrot) is not supported yet: it also puts the
FCMP++ tree layer count and tree root into that tree, which this function
does not, so the result would be wrong for a v17 block.
ParseBlockFromTemplateBlob refuses v17 templates, so a block it returned is
always one this function handles.
*/
func GetBlockHashingBlob(b serialization.Block) ([]byte, error) {
	// Source: cryptonote_format_utils.cpp
	// Original: get_block_hashing_blob(const block& b, blobdata& blob) - Line: 678-ish
	var sbh []byte = b.BlockHeader.Serialize()
	bmt := getBlockMerkleTreeHash(b)
	sbh = append(sbh, bmt[:]...)
	sbh = serialization.WriteUint(sbh, uint64(len(b.TxnHashes)+1))
	return sbh, nil
}

/*
GetBlockID

Given a block object, compute the block ID (block hash) according to Monero's protocol.

This function implements the ACTUAL Monero block hash calculation from cryptonote_format_utils.cpp:
calculate_block_hash() calls get_object_hash(get_block_hashing_blob(b)).

The critical detail: get_object_hash is a GENERIC TEMPLATE that re-serializes its input
(even if already serialized) with t_serializable_object_to_blob. For blobdata/std::string
types, this PREPENDS A VARINT LENGTH PREFIX before the raw bytes (standard Monero
string/blob field serialization).

Therefore, the block ID formula is:

	block_id = Keccak256(varint(len(hashing_blob)) ++ hashing_blob)

NOT Keccak256(hashing_blob) alone (which was the previous bug),
and NOT Keccak256(full_block_blob) (which was also wrong).

Returns an error if GetBlockHashingBlob fails (e.g., malformed block structure).

Like GetBlockHashingBlob, it implements major versions 1 to 16 only; a v17
(FCMP++ and Carrot) block ID would differ, and such templates are refused by
ParseBlockFromTemplateBlob.
*/
func GetBlockID(b serialization.Block) ([32]byte, error) {
	var zeroHash [32]byte

	// Get the hashing blob first
	hashingBlob, err := GetBlockHashingBlob(b)
	if err != nil {
		return zeroHash, err
	}

	// Prepend varint length prefix as per Monero's get_object_hash template behavior
	var prefixedBlob []byte
	prefixedBlob = serialization.WriteUint(prefixedBlob, uint64(len(hashingBlob)))
	prefixedBlob = append(prefixedBlob, hashingBlob...)

	// Hash the length-prefixed hashing blob
	return crypto.KeccakOneShot(prefixedBlob), nil
}

// Supporting hash systems
/*
getBlockMerkleTreeHash

Given a block object, this converts the transaction tree into a merkle hash tree for usage in the hashing blob
*/
func getBlockMerkleTreeHash(b serialization.Block) [32]byte {
	// Original: get_tx_tree_hash(const block& b) - cryptonote_format_utils.cpp:875-ish

	// Get the transaction hash.
	var txList [][32]byte
	txList = append(txList, getTransactionHash(b.MinerTxn))

	// Shift the hashes into a new slice, first one is the txn hash, then add all other hashes to the end.
	txList = append(txList, b.TxnHashes...)

	// Get the tree hash, this is the return.  Need to abstract some of this to a support library...
	return crypto.TreeHash(txList)
}
