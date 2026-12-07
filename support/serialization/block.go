package serialization

import (
	"encoding/binary"
)

type BlockHeader struct {
	MajorVersion uint8
	MinorVersion uint8
	Timestamp    uint64
	PreviousID   [32]byte
	// Nonce holds the four nonce bytes of the block blob read as a
	// BIG-endian integer: blob bytes aa bb cc dd give 0xaabbccdd. Monero
	// itself defines the nonce as a little-endian uint32, so this is the
	// byte-swap of the number a miner or monerod reports. Parsing and
	// Serialize agree with each other, so a block round-trips unchanged; to
	// set a nonce received as a number, convert it first, e.g. with
	// bits.ReverseBytes32, or it lands in the blob reversed. The convention
	// is kept because existing callers depend on it.
	Nonce uint32
}

func (bh BlockHeader) Serialize() []byte {
	var s []byte

	s = WriteUint(s, uint64(bh.MajorVersion))
	s = WriteUint(s, uint64(bh.MinorVersion))
	s = WriteUint(s, bh.Timestamp)

	// Previous Block ID
	var tempBlob []byte = make([]byte, 32)
	copy(tempBlob[:], bh.PreviousID[:])
	s = append(s, tempBlob...)

	// Nonce
	binary.BigEndian.PutUint32(tempBlob, bh.Nonce)
	s = append(s, tempBlob[0:4]...)

	return s
}

type Block struct {
	BlockHeader
	MinerTxn  Transaction
	TxnHashes [][32]byte
}

func (b Block) Serialize() []byte {
	var s []byte = b.BlockHeader.Serialize()
	s = append(s, b.MinerTxn.Serialize()...)
	// The count is a varint: a single byte is only right below 128 hashes.
	s = WriteUint(s, uint64(len(b.TxnHashes)))

	for _, e := range b.TxnHashes {
		s = append(s, e[:]...)
	}

	return s
}

func (b Block) GetBlob() []byte {
	return b.Serialize()
}
