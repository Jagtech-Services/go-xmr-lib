package daemon

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Jagtech-Services/go-xmr-lib/support"
	"github.com/Jagtech-Services/go-xmr-lib/support/serialization"
)

// mock answers every call with body and records the decoded request.
type mock struct {
	*Client
	last map[string]any
}

func newMock(t *testing.T, body string) *mock {
	t.Helper()
	m := &mock{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.last = nil
		_ = json.NewDecoder(r.Body).Decode(&m.last)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	m.Client = NewClient(srv.URL)
	return m
}

const headerOK = `{"id":"0","jsonrpc":"2.0","result":{"status":"OK","block_header":{
	"height":912345,"hash":"e22c","reward":7388968946286,"difficulty":815625611,
	"cumulative_difficulty":18446744073709551615,"cumulative_difficulty_top64":2,
	"wide_cumulative_difficulty":"0x2ffffffffffffffff","wide_difficulty":"0x309d758b"}}}`

// params has to be a JSON object. It used to be a string holding JSON, which
// monerod does not read as parameters.
func TestParamsAreSentAsObjects(t *testing.T) {
	m := newMock(t, headerOK)
	weird := `ab"cd\`
	if _, err := m.GetBlockHeaderByHash(context.Background(), weird); err != nil {
		t.Fatal(err)
	}
	params, ok := m.last["params"].(map[string]any)
	if !ok || params["hash"] != weird {
		t.Fatalf("get_block_header_by_hash params = %#v, want an object with the hash intact", m.last["params"])
	}
	if _, err := m.GetBlockHeaderByHeight(context.Background(), 912345); err != nil {
		t.Fatal(err)
	}
	if params, ok = m.last["params"].(map[string]any); !ok || params["height"] != float64(912345) {
		t.Fatalf("get_block_header_by_height params = %#v", m.last["params"])
	}
	if _, err := m.GetLastBlockHeader(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, present := m.last["params"]; present || m.last["method"] != "get_last_block_header" {
		t.Fatalf("get_last_block_header request = %#v", m.last)
	}
}

// A JSON-RPC error (HTTP 200) used to come back as a zero header and a nil
// error, so an unknown or orphaned hash looked like a block with reward 0.
func TestRPCErrorsAreReturned(t *testing.T) {
	m := newMock(t, `{"id":"0","jsonrpc":"2.0","error":{"code":-5,"message":"Internal error: can't get block by hash."}}`)
	calls := map[string]func() error{
		"by hash":   func() error { _, err := m.GetBlockHeaderByHash(context.Background(), "00"); return err },
		"by height": func() error { _, err := m.GetBlockHeaderByHeight(context.Background(), 1); return err },
		"last":      func() error { _, err := m.GetLastBlockHeader(context.Background()); return err },
		"template":  func() error { _, err := m.GetBlockTemplate(context.Background(), "4a", 60); return err },
		"submit":    func() error { return m.SubmitBlock(context.Background(), "00") },
	}
	for name, call := range calls {
		var rpcErr *RPCError
		if err := call(); !errors.As(err, &rpcErr) || rpcErr.Code != -5 {
			t.Errorf("%s: err = %v, want *RPCError with code -5", name, err)
		}
	}
}

func TestNonOKStatusIsAnError(t *testing.T) {
	m := newMock(t, `{"id":"0","jsonrpc":"2.0","result":{"status":"BUSY"}}`)
	if _, err := m.GetLastBlockHeader(context.Background()); !errors.Is(err, ErrStatus) || !strings.Contains(err.Error(), "BUSY") {
		t.Errorf("header: err = %v, want ErrStatus naming BUSY", err)
	}
	if _, err := m.GetBlockTemplate(context.Background(), "4a", 60); !errors.Is(err, ErrStatus) {
		t.Errorf("template: err = %v, want ErrStatus", err)
	}
	if err := m.SubmitBlock(context.Background(), "00"); !errors.Is(err, ErrStatus) {
		t.Errorf("submit: err = %v, want ErrStatus", err)
	}
}

func TestUnusableResponsesAreErrors(t *testing.T) {
	for name, body := range map[string]string{"html": "<html>", "empty": "", "no result": `{"id":"0"}`} {
		if _, err := newMock(t, body).GetLastBlockHeader(context.Background()); err == nil {
			t.Errorf("%s: got a nil error", name)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "upstream down")
	}))
	defer srv.Close()
	var httpErr *HTTPError
	if _, err := NewClient(srv.URL).GetLastBlockHeader(context.Background()); !errors.As(err, &httpErr) || httpErr.StatusCode != 502 {
		t.Errorf("502: err = %v, want *HTTPError", err)
	}
	if _, err := NewClient("").GetLastBlockHeader(context.Background()); !errors.Is(err, ErrNoEndpoint) {
		t.Errorf("no URL: err = %v, want ErrNoEndpoint", err)
	}
}

// Difficulty values are unsigned 64 bit halves of a 128 bit number. As int64
// the low half failed to decode once it passed 2^63.
func TestWideDifficulty(t *testing.T) {
	h, err := newMock(t, headerOK).GetLastBlockHeader(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.CumulativeDifficulty != 1<<64-1 || h.Reward != 7388968946286 {
		t.Fatalf("header = %+v", h)
	}
	wide, err := h.WideCumulativeDifficultyInt()
	if err != nil || wide.Text(16) != "2ffffffffffffffff" {
		t.Fatalf("wide cumulative difficulty = %v, %v", wide, err)
	}
	h.WideCumulativeDifficulty = "" // older daemons: fall back to top64/low64
	if wide, err = h.WideCumulativeDifficultyInt(); err != nil || wide.Text(16) != "2ffffffffffffffff" {
		t.Fatalf("fallback wide cumulative difficulty = %v, %v", wide, err)
	}
	h.WideDifficulty = "0xzz"
	if _, err = h.WideDifficultyInt(); err == nil {
		t.Fatal("malformed wide_difficulty parsed without error")
	}
}

const templateBlob = "0b0be2e4daec05e1c0a4a7bb5b3b658b518993017090bb110fe09402be9f07fded36391de176af0000000002a1f47401ffe5f3740192f0ffe7e545023306faf1cb524c328257f9d2ad35f78c4bb6ef0167ca60339aff0abb397a73803401c251fe844c41d6e3429efe40d017c7963bb15a4816c6ff611bf8cf3e0ac7bd5702110000000000000000000000000000000000000cd9ab785badfc78eda6ba4d7c2bd279ed450b94ab04e98a5c90ed7a989e8aae93b0c46214d0d68b23af4b7a3ab8ed6cfda825206003cbfa5d4810397a7da13f6c91b3c8617c561a11eea018bb5551cdb7c9552dbc475076e9be8740f5d462761f15d74b504dab729e9bb327e2f0d9c7ae201aa18efe8caee228269bf1c95ee6facc96ef0e2c233165a0193dbbe0fc256ac3511edbe3a981bd5d0541aa2e2b87887e1ccd4ef4e3d4355e25bdbe9ed21e4c2ab599b4d117612caf8c979ba76436413d290aa5a71339a5ccb9c2ae53798dd2d198b7415847277ea398da34fb913b7e6a42a9103d82c4ef2817d1ec47d746b6a3bb81fdaf83d35b0c49e1d6bc6aa69c6b347b1ebaa3ca077a5847a1500f17dba525f41323e3d696b36a2741146ec65e8fae1a4b38bf7dfabe511b964129117bd6d582235c0c2829e0f2fadf51979d9c6ff750bf38250cfd882d3ef7accc9e80b154187a541b0e2be6f9b6096a632c95bd50cec3019496c01345491a1f9aef4ac86b2b1148339667a05fa60e2a0d978f"

func TestGetBlockTemplate(t *testing.T) {
	const body = `{"id":"0","jsonrpc":"2.0","result":{"status":"OK","blocktemplate_blob":"BLOB","difficulty":18446744073709551615,
		"height":1914000,"reserved_offset":130,"seed_hash":"aa","next_seed_hash":"bb","seed_height":1912832}}`
	m := newMock(t, strings.Replace(body, "BLOB", templateBlob, 1))
	bt, err := m.GetBlockTemplate(context.Background(), "4a", 60)
	if err != nil {
		t.Fatal(err)
	}
	params, _ := m.last["params"].(map[string]any)
	if params["wallet_address"] != "4a" || params["reserve_size"] != float64(60) {
		t.Fatalf("params = %#v", m.last["params"])
	}
	if bt.SeedHash != "aa" || bt.NextSeedHash != "bb" || bt.SeedHeight != 1912832 || bt.Difficulty != 1<<64-1 ||
		bt.Height != 1914000 || bt.ReservedOffset != 130 || bt.RawTemplate != templateBlob {
		t.Fatalf("template = %+v", bt)
	}
	if got := hex.EncodeToString(bt.Template.GetBlob()); got != templateBlob {
		t.Fatal("parsed template does not serialize back to the daemon's blob")
	}

	// A blob that does not parse is reported as such, not as a zero template.
	m = newMock(t, strings.Replace(body, "BLOB", "00", 1))
	bt, err = m.GetBlockTemplate(context.Background(), "4a", 60)
	if !errors.Is(err, support.ErrBlobTruncated) {
		t.Fatalf("malformed blob: err = %v, want ErrBlobTruncated", err)
	}
	if !reflect.DeepEqual(bt, BlockTemplate{}) {
		t.Fatalf("malformed blob: template = %+v, want the zero value", bt)
	}
}

// v17Blob is a Monero v17 template in the layout of seraphis-migration
// v0.19.0.0-beta.3.1: a Carrot miner output (tag 0x01, 32-byte key, 3-byte
// view tag, 16-byte encrypted anchor) and the FCMP++ tree layer count and
// root after the transaction hashes. support.TestV17TemplateIsUnsupported
// covers the layouts in detail.
func v17Blob() string {
	var s []byte
	s = append(s, 17, 17)
	s = serialization.WriteUint(s, 1800000000)
	s = append(s, bytes.Repeat([]byte{0xaa}, 32)...)
	s = append(s, 0, 0, 0, 0)                  // nonce
	s = append(s, 2)                           // tx version
	s = serialization.WriteUint(s, 3700000+60) // unlock time
	s = append(s, 1, 0xff)                     // one coinbase input
	s = serialization.WriteUint(s, 3700000)    // height
	s = append(s, 1)                           // one output
	s = serialization.WriteUint(s, 600000000000)
	s = append(s, 0x01) // txout_to_carrot_v1
	s = append(s, bytes.Repeat([]byte{0xbb}, 32)...)
	s = append(s, 1, 2, 3)
	s = append(s, bytes.Repeat([]byte{0xdd}, 16)...)
	extra := append([]byte{1}, bytes.Repeat([]byte{0xcc}, 32)...)
	extra = append(extra, 2, 8)
	extra = append(extra, make([]byte, 8)...)
	s = serialization.WriteUint(s, uint64(len(extra)))
	s = append(s, extra...)
	s = append(s, 0) // RingCT type null
	s = append(s, 0) // no transactions
	s = append(s, 5) // fcmp_pp_n_tree_layers
	s = append(s, bytes.Repeat([]byte{0xee}, 32)...)
	return hex.EncodeToString(s)
}

// support cannot parse a v17 template yet. GetBlockTemplate still returns
// what the daemon sent, so that a caller can read the seeds (to pre-warm
// next_seed_hash) and the major version, and parse the blob elsewhere.
func TestGetBlockTemplateUnsupportedBlobKeepsDaemonFields(t *testing.T) {
	blob := v17Blob()
	seedHash := strings.Repeat("1", 64)
	nextSeedHash := strings.Repeat("2", 64)
	m := newMock(t, `{"id":"0","jsonrpc":"2.0","result":{"status":"OK","blocktemplate_blob":"`+blob+`",
		"blockhashing_blob":"00","difficulty":360000000000,"height":3700000,"reserved_offset":130,
		"seed_hash":"`+seedHash+`","next_seed_hash":"`+nextSeedHash+`","seed_height":3698688}}`)
	bt, err := m.GetBlockTemplate(context.Background(), "4a", 60)
	if !errors.Is(err, support.ErrUnsupportedBlock) {
		t.Fatalf("err = %v, want ErrUnsupportedBlock", err)
	}
	if bt.RawTemplate != blob || bt.SeedHash != seedHash || bt.NextSeedHash != nextSeedHash ||
		bt.SeedHeight != 3698688 || bt.Height != 3700000 || bt.Difficulty != 360000000000 ||
		bt.ReservedOffset != 130 || bt.RawResponse.Result.BlocktemplateBlob != blob {
		t.Fatalf("template = %+v, want the daemon's fields", bt)
	}
	if !reflect.DeepEqual(bt.Template, serialization.Block{}) {
		t.Fatalf("Template = %+v, want the zero value", bt.Template)
	}
	// The major version is the blob's first varint.
	if !strings.HasPrefix(bt.RawTemplate, "11") {
		t.Fatalf("blob starts with %q, want major version 17", bt.RawTemplate[:2])
	}
}

func TestSubmitBlock(t *testing.T) {
	m := newMock(t, `{"id":"0","jsonrpc":"2.0","result":{"status":"OK"}}`)
	if err := m.SubmitBlock(context.Background(), "0b0b"); err != nil {
		t.Fatal(err)
	}
	params, ok := m.last["params"].([]any)
	if m.last["method"] != "submit_block" || !ok || len(params) != 1 || params[0] != "0b0b" {
		t.Fatalf("request = %#v, want submit_block with params [\"0b0b\"]", m.last)
	}
}

func TestPackageFunctionsUseEnvironment(t *testing.T) {
	m := newMock(t, headerOK)
	t.Setenv("MONERO_DAEMON", m.URL)
	if h, err := GetBlockHeaderByHeight(context.Background(), 912345); err != nil || h.Height != 912345 {
		t.Fatalf("h = %+v, err = %v", h, err)
	}
	if _, err := GetBlockHeaderByHeight(context.Background(), -1); err == nil {
		t.Fatal("negative height accepted")
	}
	t.Setenv("MONERO_DAEMON", "")
	if _, err := GetLastBlockHeader(context.Background()); !errors.Is(err, ErrNoEndpoint) {
		t.Fatalf("err = %v, want ErrNoEndpoint", err)
	}
}
