package serialization

import "bytes"

// Transaction Inputs
type TransactionInGenesis struct {
	Height uint64
	Used   bool
}

func (tig TransactionInGenesis) Serialize() []byte {
	var s []byte = []byte{0xff}
	s = WriteUint(s, tig.Height)
	return s
}

type TransactionInToScript struct {
	PreviousHash   [32]byte
	PreviousOutput uint64
	SignatureSet   []uint8
	Used           bool
}

type TransactionInToScriptHash struct {
	PreviousHash   [32]byte
	PreviousOutput uint64
	Script         TransactionOutToScript
	SignatureSet   []uint8
	Used           bool
}

type TransactionInToKey struct {
	Amount     uint64    // Amount of coin transferred
	KeyOffsets []uint64  // Key offsets are numeric ID's
	KeyImage   [32]uint8 // Key Image is a hex
	Used       bool
}

type TransactionIn struct {
	Genesis    TransactionInGenesis
	Script     TransactionInToScript
	ScriptHash TransactionInToScriptHash
	Key        TransactionInToKey
}

func (ti TransactionIn) Serialize() []byte {
	var s []byte
	if ti.Genesis.Used {
		s = append(s, ti.Genesis.Serialize()...)
	}
	return s
}

// Transaction Outputs
type TransactionOutToScript struct {
	PublicKey [32]byte
	Script    []uint8
	Used      bool
}

type TransactionOutToScriptHash struct {
	Hash [32]byte
	Used bool
}

// TransactionOutToKey is a txout_to_key or txout_to_tagged_key output.
// Version holds the output-type tag (0x02 or 0x03) and TaggedKey the view tag,
// which is only present, and only serialized, for type 0x03.
type TransactionOutToKey struct {
	Version   [1]byte
	PublicKey [32]byte
	Used      bool
	TaggedKey [1]byte
}

func (totk TransactionOutToKey) Serialize() []byte {
	var s = []byte{totk.Version[0]}
	s = append(s, totk.PublicKey[:]...)
	if totk.Version[0] == 3 {
		s = append(s, totk.TaggedKey[0])
	}
	return s
}

type TransactionOut struct {
	Amount     uint64
	Script     TransactionOutToScript
	ScriptHash TransactionOutToScriptHash
	Key        TransactionOutToKey
}

func (to TransactionOut) Serialize() []byte {
	var s []byte
	s = WriteUint(s, to.Amount)
	if to.Key.Used {
		s = append(s, to.Key.Serialize()...)
	}
	return s
}

type TransactionPrefix struct {
	Version         uint64
	UnlockTime      uint64
	TransactionsIn  []TransactionIn
	TransactionsOut []TransactionOut
	Extra           TxExtra
}

func (tp TransactionPrefix) Serialize() []byte {
	// varint - Version
	// varint - unlocked_time
	// Vector store of the vin
	// Vector store of the vout
	// Slap on that extra data.  Mmmmm.  Extra.  Data.  Nomnom.
	var s []byte
	s = WriteUint(s, tp.Version)
	s = WriteUint(s, tp.UnlockTime)
	s = WriteUint(s, uint64(len(tp.TransactionsIn)))
	for _, e := range tp.TransactionsIn {
		s = append(s, e.Serialize()...)
	}
	s = WriteUint(s, uint64(len(tp.TransactionsOut)))
	for _, e := range tp.TransactionsOut {
		s = append(s, e.Serialize()...)
	}
	extraEnc := tp.Extra.Serialize()
	s = WriteUint(s, uint64(len(extraEnc)))
	s = append(s, extraEnc...)
	return s
}

type Transaction struct {
	TransactionPrefix
	Signatures [][32]byte
}

func (t Transaction) Serialize() []byte {
	// Cheating, as our ringCT sing type is 0
	var s []byte = t.TransactionPrefix.Serialize()
	s = append(s, 0)
	return s
}

// tx_extra field tags, from Monero's tx_extra.h.
const (
	txExtraTagPadding           = 0x00
	txExtraTagPubKey            = 0x01
	txExtraTagNonce             = 0x02
	txExtraTagMergeMining       = 0x03
	txExtraTagAdditionalPubKeys = 0x04
	txExtraTagMinerGate         = 0xDE
)

// TxExtra is the miner transaction's tx_extra field.
//
// A TxExtra produced by ConstructTXExtra remembers the order its fields were
// read in, so Serialize reproduces the original bytes exactly. One built by
// hand is serialized in a fixed order: merge-mining tag, public key, nonce,
// additional public keys, MinerGate tag, padding.
type TxExtra struct {
	// Padding is the run of zero bytes at TX_EXTRA_TAG_PADDING (0x00),
	// including the tag byte itself, which is also zero.
	Padding *[]byte
	// PubKey is the 32 byte transaction public key (tag 0x01). Omitted from
	// a hand-built TxExtra when empty.
	PubKey []byte
	// Nonce is the extra nonce (tag 0x02), the space reserved with
	// reserve_size. A nil Nonce in a hand-built TxExtra omits the field; a
	// non-nil empty one writes a zero-length field.
	Nonce []byte
	// MergeMiningTag is the merge-mining field's payload (tag 0x03). When it
	// is set on a parsed TxExtra that did not carry one, it is written first.
	MergeMiningTag []byte
	// AddlPubKeys is the raw payload of tag 0x04 (a varint count followed by
	// that many 32 byte keys). It is written but not parsed.
	AddlPubKeys *[]byte
	// MystMGTag is the payload of TX_EXTRA_MYSTERIOUS_MINERGATE_TAG (0xDE).
	// It is written but not parsed.
	MystMGTag *[]byte

	// order is the sequence of tags ConstructTXExtra read, nil for a
	// hand-built value.
	order []byte
}

func (txe *TxExtra) Serialize() []byte {
	var s []byte
	order := txe.order
	parsed := order != nil
	if !parsed {
		if len(txe.MergeMiningTag) != 0 {
			order = append(order, txExtraTagMergeMining)
		}
		if len(txe.PubKey) != 0 {
			order = append(order, txExtraTagPubKey)
		}
		if txe.Nonce != nil {
			order = append(order, txExtraTagNonce)
		}
	} else if len(txe.MergeMiningTag) != 0 && bytes.IndexByte(order, txExtraTagMergeMining) < 0 {
		order = append([]byte{txExtraTagMergeMining}, order...)
	}
	for _, tag := range order {
		switch tag {
		case txExtraTagPadding:
			s = append(s, 0x00)
		case txExtraTagPubKey:
			s = append(s, txExtraTagPubKey)
			s = append(s, txe.PubKey...)
		case txExtraTagNonce:
			s = append(s, txExtraTagNonce)
			s = WriteUint(s, uint64(len(txe.Nonce)))
			s = append(s, txe.Nonce...)
		case txExtraTagMergeMining:
			s = append(s, txExtraTagMergeMining)
			s = WriteUint(s, uint64(len(txe.MergeMiningTag)))
			s = append(s, txe.MergeMiningTag...)
		}
	}
	if txe.AddlPubKeys != nil {
		s = append(s, txExtraTagAdditionalPubKeys)
		s = append(s, *txe.AddlPubKeys...)
	}
	if txe.MystMGTag != nil {
		s = append(s, txExtraTagMinerGate)
		s = WriteUint(s, uint64(len(*txe.MystMGTag)))
		s = append(s, *txe.MystMGTag...)
	}
	// Padding has to come last: a daemon treats everything after the tag as
	// padding. For a parsed value it was already written in place above.
	if !parsed && txe.Padding != nil {
		s = append(s, make([]byte, len(*txe.Padding))...)
	}
	return s
}

// UpdateNonce overwrites the extra nonce with in, zero-padded on the right to
// the length the nonce already has, so the transaction's size never changes.
// It returns ErrNonceTooLong if in is longer than the existing nonce. in is
// copied; the caller may reuse it.
func (txe *TxExtra) UpdateNonce(in []byte) error {
	if len(in) > len(txe.Nonce) {
		return ErrNonceTooLong
	}
	newNonce := make([]byte, len(txe.Nonce))
	copy(newNonce, in)
	txe.Nonce = newNonce
	return nil
}

// readExtraField reads a varint length and that many bytes from the front of
// in, returning the field and what follows it.
func readExtraField(in []byte) (field []byte, rest []byte, err error) {
	n, rest, err := ReadUint(in)
	if err != nil || n > uint64(len(rest)) {
		return nil, nil, ErrTxExtraTruncated
	}
	return rest[:n], rest[n:], nil
}

// ConstructTXExtra parses a tx_extra field holding padding, a transaction
// public key, an extra nonce and a merge-mining tag, in any order. Any other
// tag returns ErrUnhandledTxExtraTag, a field that runs past the end of the
// input returns ErrTxExtraTruncated, and a second public key, nonce or
// merge-mining tag returns ErrDuplicateTxExtraTag.
func ConstructTXExtra(in []byte) (TxExtra, error) {
	mutable := in
	extra := TxExtra{
		MergeMiningTag: make([]byte, 0),
		order:          make([]byte, 0, 4),
	}
	var seen [4]bool
	for len(mutable) != 0 {
		tag := mutable[0]
		if tag > txExtraTagMergeMining {
			return extra, ErrUnhandledTxExtraTag
		}
		if tag != txExtraTagPadding {
			if seen[tag] {
				return extra, ErrDuplicateTxExtraTag
			}
			seen[tag] = true
		}
		extra.order = append(extra.order, tag)
		mutable = mutable[1:]
		switch tag {
		case txExtraTagPadding:
			if extra.Padding == nil {
				extra.Padding = &[]byte{}
			}
			*extra.Padding = append(*extra.Padding, 0)
		case txExtraTagPubKey:
			if len(mutable) < 32 {
				return extra, ErrTxExtraTruncated
			}
			extra.PubKey = bytes.Clone(mutable[:32])
			mutable = mutable[32:]
		case txExtraTagNonce:
			field, rest, err := readExtraField(mutable)
			if err != nil {
				return extra, err
			}
			extra.Nonce = append(make([]byte, 0, len(field)), field...)
			mutable = rest
		case txExtraTagMergeMining:
			field, rest, err := readExtraField(mutable)
			if err != nil {
				return extra, err
			}
			extra.MergeMiningTag = append(extra.MergeMiningTag, field...)
			mutable = rest
		}
	}
	return extra, nil
}
