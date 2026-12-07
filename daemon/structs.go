package daemon

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/Jagtech-Services/go-xmr-lib/support/serialization"
)

type BlockHeader struct {
	BlockSize   int `json:"block_size"`
	BlockWeight int `json:"block_weight"`
	// CumulativeDifficulty is the low 64 bits; see WideCumulativeDifficultyInt.
	CumulativeDifficulty      uint64 `json:"cumulative_difficulty"`
	CumulativeDifficultyTop64 uint64 `json:"cumulative_difficulty_top64"`
	Depth                     int    `json:"depth"`
	// Difficulty is the low 64 bits; see WideDifficultyInt.
	Difficulty               uint64 `json:"difficulty"`
	DifficultyTop64          uint64 `json:"difficulty_top64"`
	Hash                     string `json:"hash"`
	Height                   int    `json:"height"`
	LongTermWeight           int    `json:"long_term_weight"`
	MajorVersion             int    `json:"major_version"`
	MinerTxHash              string `json:"miner_tx_hash"`
	MinorVersion             int    `json:"minor_version"`
	Nonce                    int    `json:"nonce"`
	NumTxes                  int    `json:"num_txes"`
	OrphanStatus             bool   `json:"orphan_status"`
	PowHash                  string `json:"pow_hash"`
	PrevHash                 string `json:"prev_hash"`
	Reward                   uint64 `json:"reward"`
	Timestamp                int    `json:"timestamp"`
	WideCumulativeDifficulty string `json:"wide_cumulative_difficulty"`
	WideDifficulty           string `json:"wide_difficulty"`
}

// WideDifficultyInt returns the block's full 128 bit difficulty.
func (h BlockHeader) WideDifficultyInt() (*big.Int, error) {
	return wide(h.WideDifficulty, h.DifficultyTop64, h.Difficulty)
}

// WideCumulativeDifficultyInt returns the full 128 bit cumulative difficulty.
func (h BlockHeader) WideCumulativeDifficultyInt() (*big.Int, error) {
	return wide(h.WideCumulativeDifficulty, h.CumulativeDifficultyTop64, h.CumulativeDifficulty)
}

// wide parses monerod's "0x..." 128 bit value, falling back to the top64/low64
// pair for daemons that do not send the string.
func wide(hexValue string, top, low uint64) (*big.Int, error) {
	if hexValue == "" {
		v := new(big.Int).SetUint64(top)
		return v.Or(v.Lsh(v, 64), new(big.Int).SetUint64(low)), nil
	}
	digits := strings.TrimPrefix(strings.TrimPrefix(hexValue, "0x"), "0X")
	v, ok := new(big.Int).SetString(digits, 16)
	if !ok || digits == "" || v.Sign() < 0 {
		return nil, fmt.Errorf("xmr daemon rpc: %q is not a hex difficulty", hexValue)
	}
	return v, nil
}

type BlockTemplate struct {
	SeedHash string
	// NextSeedHash is the seed of the next RandomX epoch, empty until the
	// daemon knows it. A pool can use it to prepare the next cache early.
	NextSeedHash string
	SeedHeight   int
	Template     serialization.Block
	// Difficulty is the low 64 bits; RawResponse.Result has the wide form.
	Difficulty  uint64
	Height      int
	RawTemplate string
	// ReservedOffset is monerod's reserved_offset: where the reserved extra
	// nonce starts in the template blob. monerod assumes a one byte length
	// in front of the nonce, so for a reserve size of 128 or more (a two
	// byte length) it is one too low. Template.MinerTxn.Extra.UpdateNonce
	// does not depend on it.
	ReservedOffset int
	RawResponse    BlockTemplateResponse
}

type BlockHeaderResponse struct {
	ID      string    `json:"id"`
	Jsonrpc string    `json:"jsonrpc"`
	Error   *RPCError `json:"error,omitempty"`
	Result  struct {
		BlockHeader BlockHeader `json:"block_header"`
		Credits     int         `json:"credits"`
		Status      string      `json:"status"`
		TopHash     string      `json:"top_hash"`
		Untrusted   bool        `json:"untrusted"`
	} `json:"result"`
}

type BlockTemplateResponse struct {
	ID      string    `json:"id"`
	Jsonrpc string    `json:"jsonrpc"`
	Error   *RPCError `json:"error,omitempty"`
	Result  struct {
		BlockhashingBlob  string `json:"blockhashing_blob"`
		BlocktemplateBlob string `json:"blocktemplate_blob"`
		Difficulty        uint64 `json:"difficulty"`
		DifficultyTop64   uint64 `json:"difficulty_top64"`
		ExpectedReward    uint64 `json:"expected_reward"`
		Height            int    `json:"height"`
		NextSeedHash      string `json:"next_seed_hash"`
		PrevHash          string `json:"prev_hash"`
		ReservedOffset    int    `json:"reserved_offset"`
		SeedHash          string `json:"seed_hash"`
		SeedHeight        int    `json:"seed_height"`
		Status            string `json:"status"`
		Untrusted         bool   `json:"untrusted"`
		WideDifficulty    string `json:"wide_difficulty"`
	} `json:"result"`
}

// WideDifficultyInt returns the template's full 128 bit difficulty.
func (r BlockTemplateResponse) WideDifficultyInt() (*big.Int, error) {
	return wide(r.Result.WideDifficulty, r.Result.DifficultyTop64, r.Result.Difficulty)
}

type SubmitBlockResponse struct {
	ID      string    `json:"id"`
	Jsonrpc string    `json:"jsonrpc"`
	Error   *RPCError `json:"error,omitempty"`
	Result  struct {
		Status string `json:"status"`
	} `json:"result"`
}

// GenericParamsRequest is a JSON-RPC request with parameters. Params must
// marshal to a JSON object or array; a pre-rendered JSON string is sent as a
// string, which monerod does not read as parameters.
type GenericParamsRequest struct {
	Jsonrpc string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type GenericJSONRPCRequest struct {
	Jsonrpc string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
}
