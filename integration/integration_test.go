//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Jagtech-Services/go-xmr-lib/daemon"
	"github.com/Jagtech-Services/go-xmr-lib/hashValidation"
	"github.com/Jagtech-Services/go-xmr-lib/support"
	"github.com/Jagtech-Services/go-xmr-lib/wallet"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

var (
	daemonURL  = env("MONERO_DAEMON", "http://127.0.0.1:28081/json_rpc")
	walletURL  = env("MONERO_WALLET", "http://127.0.0.1:28083/json_rpc")
	randomxURL = env("RANDOMX_SERVICE_ADDR", "http://127.0.0.1:39093")

	d  = daemon.NewClient(daemonURL)
	w  = wallet.NewClient(walletURL)
	rx = hashValidation.NewRXVerifier(randomxURL)

	// address is the test wallet's primary address, which every mined block pays.
	address string
)

// coin is one XMR in atomic units.
const coin = 1_000_000_000_000

// rpc makes a JSON-RPC call the library has no wrapper for (test setup only).
func rpc(url, method string, params, result any) error {
	req := map[string]any{"jsonrpc": "2.0", "id": "0", "method": method}
	if params != nil {
		req["params"] = params
	}
	body, _ := json.Marshal(req)
	client := http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var env struct {
		Error *struct {
			Code    int
			Message string
		}
		Result json.RawMessage
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if env.Error != nil {
		return fmt.Errorf("%s: %s (code %d)", method, env.Error.Message, env.Error.Code)
	}
	if result != nil {
		return json.Unmarshal(env.Result, result)
	}
	return nil
}

// mine adds n blocks paying the test wallet and lets the wallet catch up.
func mine(n int) error {
	if err := rpc(daemonURL, "generateblocks", map[string]any{"amount_of_blocks": n, "wallet_address": address}, nil); err != nil {
		return err
	}
	return rpc(walletURL, "refresh", map[string]any{}, nil)
}

func waitFor(what string, probe func() error) error {
	deadline := time.Now().Add(90 * time.Second)
	for {
		err := probe()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is not reachable: %w", what, err)
		}
		time.Sleep(time.Second)
	}
}

func TestMain(m *testing.M) {
	ctx := context.Background()
	setup := func() error {
		if err := waitFor("monerod at "+daemonURL, func() error { _, err := d.GetLastBlockHeader(ctx); return err }); err != nil {
			return err
		}
		if err := waitFor("monero-wallet-rpc at "+walletURL, func() error { return rpc(walletURL, "get_version", nil, nil) }); err != nil {
			return err
		}
		if err := waitFor("randomx-service at "+randomxURL, func() error { _, err := rx.InfoWithContext(ctx); return err }); err != nil {
			return err
		}
		name := fmt.Sprintf("integration-%d", time.Now().UnixNano())
		if err := rpc(walletURL, "create_wallet", map[string]any{"filename": name, "password": "", "language": "English"}, nil); err != nil {
			return err
		}
		var addr struct{ Address string }
		if err := rpc(walletURL, "get_address", map[string]any{"account_index": 0}, &addr); err != nil {
			return err
		}
		address = addr.Address
		// Coinbase outputs unlock after 60 blocks, and the wallet spends two
		// outputs per transfer where it can. 460 blocks leave 400 spendable
		// outputs: enough for the 135 transfers of
		// TestBlockWithManyTransactions with room to spare.
		return mine(460)
	}
	if err := setup(); err != nil {
		fmt.Fprintln(os.Stderr, "integration setup failed:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// The parameters have to arrive as a JSON object. If monerod could not read
// them, a height lookup would not return the height that was asked for.
func TestDaemonHeaderLookups(t *testing.T) {
	ctx := context.Background()
	tip, err := d.GetLastBlockHeader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tip.Height < 200 || len(tip.Hash) != 64 {
		t.Fatalf("tip = %+v", tip)
	}
	for _, height := range []uint64{1, 57, uint64(tip.Height)} {
		byHeight, err := d.GetBlockHeaderByHeight(ctx, height)
		if err != nil {
			t.Fatalf("height %d: %v", height, err)
		}
		if uint64(byHeight.Height) != height {
			t.Fatalf("asked for height %d, got %d", height, byHeight.Height)
		}
		byHash, err := d.GetBlockHeaderByHash(ctx, byHeight.Hash)
		if err != nil {
			t.Fatalf("hash %s: %v", byHeight.Hash, err)
		}
		if byHash != byHeight {
			t.Fatalf("by hash %+v != by height %+v", byHash, byHeight)
		}
		if wide, err := byHeight.WideDifficultyInt(); err != nil || !wide.IsUint64() || wide.Uint64() != byHeight.Difficulty {
			t.Fatalf("wide difficulty %v (%v) disagrees with difficulty %d", wide, err, byHeight.Difficulty)
		}
	}

	var rpcErr *daemon.RPCError
	if _, err := d.GetBlockHeaderByHash(ctx, strings.Repeat("ab", 32)); !errors.As(err, &rpcErr) {
		t.Errorf("unknown hash: err = %v, want *RPCError", err)
	}
	if _, err := d.GetBlockHeaderByHeight(ctx, uint64(tip.Height)+1000); !errors.As(err, &rpcErr) {
		t.Errorf("height past the tip: err = %v, want *RPCError", err)
	}
	if _, err := d.GetBlockTemplate(ctx, "not-an-address", 60); !errors.As(err, &rpcErr) {
		t.Errorf("bad wallet address: err = %v, want *RPCError", err)
	}
	if err := d.SubmitBlock(ctx, "00"); !errors.As(err, &rpcErr) {
		t.Errorf("garbage block: err = %v, want *RPCError", err)
	}
}

// checkTemplate asserts everything the library derives from a template agrees
// with what monerod itself says about it.
func checkTemplate(t *testing.T, bt daemon.BlockTemplate) {
	t.Helper()
	if got := hex.EncodeToString(bt.Template.GetBlob()); got != bt.RawTemplate {
		t.Fatalf("template does not serialize back to the daemon's blob\n got %s\nwant %s", got, bt.RawTemplate)
	}
	hashingBlob, err := support.GetBlockHashingBlob(bt.Template)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(hashingBlob); got != bt.RawResponse.Result.BlockhashingBlob {
		t.Fatalf("hashing blob differs from the daemon's\n got %s\nwant %s", got, bt.RawResponse.Result.BlockhashingBlob)
	}
}

// submit sends the block and asserts monerod accepted it as the new tip under
// the ID the library computed.
func submit(t *testing.T, bt daemon.BlockTemplate) daemon.BlockHeader {
	t.Helper()
	ctx := context.Background()
	id, err := support.GetBlockID(bt.Template)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SubmitBlock(ctx, hex.EncodeToString(bt.Template.GetBlob())); err != nil {
		t.Fatalf("submit_block: %v", err)
	}
	tip, err := d.GetLastBlockHeader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tip.Hash != hex.EncodeToString(id[:]) {
		t.Fatalf("daemon's tip is %s, GetBlockID computed %x", tip.Hash, id)
	}
	if tip.Height != bt.Height || tip.NumTxes != len(bt.Template.TxnHashes) {
		t.Fatalf("tip height %d with %d txs, want height %d with %d", tip.Height, tip.NumTxes, bt.Height, len(bt.Template.TxnHashes))
	}
	return tip
}

// Fetch a template at every interesting reserve size, fill the reserved space,
// change the nonce, and have monerod accept the result.
func TestTemplateRoundTripAndSubmit(t *testing.T) {
	ctx := context.Background()
	for _, reserve := range []int{0, 1, 60, 127, 128, 200, 255} {
		bt, err := d.GetBlockTemplate(ctx, address, reserve)
		if err != nil {
			t.Fatalf("reserve %d: %v", reserve, err)
		}
		checkTemplate(t, bt)
		if got := len(bt.Template.MinerTxn.Extra.Nonce); got != reserve {
			t.Fatalf("reserve %d: parsed a %d byte extra nonce", reserve, got)
		}
		if reserve > 0 {
			// reserved_offset must point at the extra nonce in the blob.
			//
			// monerod computes it as "end of the tx public key + 2", which
			// assumes a one byte length in front of the nonce. From 128
			// bytes up that length is a two byte varint, so monerod's
			// offset is one short and points at the length's second byte.
			fill := bytes.Repeat([]byte{0xa5}, reserve)
			if err := bt.Template.MinerTxn.Extra.UpdateNonce(fill); err != nil {
				t.Fatal(err)
			}
			blob := bt.Template.GetBlob()
			offset := bt.ReservedOffset
			if reserve >= 128 {
				offset++
			}
			if !bytes.Equal(blob[offset:offset+reserve], fill) {
				t.Fatalf("reserve %d: extra nonce is not at offset %d (reserved_offset %d)", reserve, offset, bt.ReservedOffset)
			}
		}
		bt.Template.Nonce = 0x01020304
		tip := submit(t, bt)
		// BlockHeader.Nonce is the blob's bytes read big-endian; monerod
		// reports the same bytes as a little-endian number.
		if uint32(tip.Nonce) != bits.ReverseBytes32(0x01020304) {
			t.Fatalf("daemon reports nonce %#x for Template.Nonce 0x01020304", tip.Nonce)
		}
	}
	if err := rpc(walletURL, "refresh", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
}

// The library's hashing blob, hashed by randomx-service under the template's
// seed, must be the proof of work monerod computes for the same block.
func TestRandomXMatchesDaemon(t *testing.T) {
	ctx := context.Background()
	bt, err := d.GetBlockTemplate(ctx, address, 60)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := hex.DecodeString(bt.SeedHash)
	if err != nil || len(seed) != 32 {
		t.Fatalf("seed_hash %q: %v", bt.SeedHash, err)
	}
	for nonce := uint32(0); nonce < 3; nonce++ {
		bt.Template.Nonce = nonce
		hashingBlob, _ := support.GetBlockHashingBlob(bt.Template)
		got, err := rx.HashWithContext(ctx, hashingBlob, seed)
		if err != nil {
			t.Fatal(err)
		}
		var want string
		err = rpc(daemonURL, "calc_pow", map[string]any{
			"major_version": bt.Template.MajorVersion,
			"height":        bt.Height,
			// Despite its name this is hashed as given, so it has to be
			// the hashing blob, not the block.
			"block_blob": hex.EncodeToString(hashingBlob),
			"seed_hash":  bt.SeedHash,
		}, &want)
		if err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(got) != want {
			t.Fatalf("nonce %d: randomx-service says %x, monerod says %s", nonce, got, want)
		}
	}

	info, err := rx.InfoWithContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// monerod's proof of work for this chain is RandomX v1.
	if info.Algorithm != hashValidation.AlgorithmRX0 {
		t.Fatalf("randomx-service defaults to %s; this chain needs %s", info.Algorithm, hashValidation.AlgorithmRX0)
	}
	if err := rx.CheckAlgorithm(ctx, hashValidation.AlgorithmRX0); err != nil {
		t.Errorf("CheckAlgorithm(rx/0): %v", err)
	}
	if err := rx.CheckAlgorithm(ctx, hashValidation.AlgorithmRX2); !errors.Is(err, hashValidation.ErrAlgorithmMismatch) {
		t.Errorf("CheckAlgorithm(rx/2) on a verifier that gets rx/0: err = %v", err)
	}

	hashingBlob, _ := support.GetBlockHashingBlob(bt.Template)
	rx0, err := rx.HashWithContext(ctx, hashingBlob, seed)
	if err != nil {
		t.Fatal(err)
	}

	// A service that selects the variant per request: asking for rx/0 must
	// give the hash monerod agreed with above, and rx/2 a different one from
	// the same seed. There is no chain to compare rx/2 against yet; its
	// correctness is covered by the reference vectors.
	if info.Supports(hashValidation.AlgorithmRX0) {
		got, err := rx.HashAlgorithmWithContext(ctx, hashValidation.AlgorithmRX0, hashingBlob, seed)
		if err != nil || !bytes.Equal(got, rx0) {
			t.Errorf("explicit rx/0 = %x, %v; want %x", got, err, rx0)
		}
	}
	if info.Supports(hashValidation.AlgorithmRX2) {
		rx2, err := rx.HashAlgorithmWithContext(ctx, hashValidation.AlgorithmRX2, hashingBlob, seed)
		if err != nil {
			t.Fatalf("rx/2: %v", err)
		}
		if bytes.Equal(rx2, rx0) {
			t.Errorf("rx/2 and rx/0 gave the same hash %x", rx0)
		}
		again, err := rx.HashAlgorithmWithContext(ctx, hashValidation.AlgorithmRX2, hashingBlob, seed)
		if err != nil || !bytes.Equal(again, rx2) {
			t.Errorf("rx/2 is not repeatable: %x then %x (%v)", rx2, again, err)
		}
		v2 := hashValidation.NewRXVerifier(randomxURL)
		if err := v2.SetAlgorithm(hashValidation.AlgorithmRX2); err != nil {
			t.Fatal(err)
		}
		if err := v2.CheckAlgorithm(ctx, hashValidation.AlgorithmRX2); err != nil {
			t.Errorf("CheckAlgorithm(rx/2) on a verifier set to rx/2: %v", err)
		}
		got, err := v2.HashWithContext(ctx, hashingBlob, seed)
		if err != nil || !bytes.Equal(got, rx2) {
			t.Errorf("verifier set to rx/2 = %x, %v; want %x", got, err, rx2)
		}
	} else {
		t.Logf("randomx-service %s does not offer rx/2; skipping that leg", info.RandomxService)
	}

	// The verifier must recover when its seed is evicted behind its back:
	// another client pushes as many seeds as the service has slots.
	slots := info.SeedSlots
	if slots < 1 {
		slots = 1
	}
	other := hashValidation.NewRXVerifier(randomxURL)
	for i := 0; i < slots; i++ {
		if err := other.ForceSeedWithContext(ctx, []byte(fmt.Sprintf("some other seed %d", i))); err != nil {
			t.Fatal(err)
		}
	}
	after, err := rx.HashWithContext(ctx, hashingBlob, seed)
	if err != nil {
		t.Fatalf("hash after the seed was evicted: %v", err)
	}
	if !bytes.Equal(after, rx0) {
		t.Errorf("hash after the seed was evicted and pushed again = %x, want %x", after, rx0)
	}

	// What the fork reports about itself from 1.2.0. The seed was just
	// hashed with, so it is in a ready slot.
	info, err = rx.InfoWithContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Build == "" {
		t.Logf("randomx-service %s does not report its slots; skipping that leg", info.RandomxService)
		return
	}
	if info.RandomX == "" || (info.Mode != hashValidation.ModeLight && info.Mode != hashValidation.ModeFullMemory) {
		t.Errorf("info: randomx = %q, mode = %q", info.RandomX, info.Mode)
	}
	if len(info.Slots) != info.SeedSlots {
		t.Errorf("info lists %d slots, seed_slots is %d", len(info.Slots), info.SeedSlots)
	}
	if info.Builds == 0 {
		t.Errorf("info counts no builds, after hashing: %+v", info)
	}
	var ready []string
	held := false
	for i, slot := range info.Slots {
		if slot.Slot != i {
			t.Errorf("slot %d is numbered %d", i, slot.Slot)
		}
		switch slot.State {
		case hashValidation.SlotReady:
			ready = append(ready, slot.Seed)
			held = held || slot.Seed == hex.EncodeToString(seed)
		case hashValidation.SlotBuilding:
			if slot.Seed == "" {
				t.Errorf("slot %d is building without a seed", i)
			}
		case hashValidation.SlotEmpty:
			if slot.Seed != "" {
				t.Errorf("slot %d is empty with seed %s", i, slot.Seed)
			}
		default:
			t.Errorf("slot %d has state %q", i, slot.State)
		}
	}
	if !held {
		t.Errorf("no ready slot holds the seed just hashed with: %+v", info.Slots)
	}
	// Seeds lists the same seeds as the ready slots, in order of use.
	seeds := slices.Clone(info.Seeds)
	slices.Sort(seeds)
	slices.Sort(ready)
	if !slices.Equal(seeds, ready) {
		t.Errorf("seeds = %q, the ready slots hold %q", info.Seeds, ready)
	}
}

func transferTo(amount uint64) wallet.XMRWalletTransfer {
	return wallet.XMRWalletTransfer{
		Destinations: []wallet.XMRPayment{{Amount: amount, Address: address}},
		RingSize:     16,
		GetTxKey:     true,
	}
}

func TestWalletTransfers(t *testing.T) {
	ctx := context.Background()

	receipt, err := w.SendXMR(ctx, transferTo(coin))
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if len(receipt.Result.TxHash) != 64 || receipt.Result.Amount != coin || receipt.Result.Fee == 0 {
		t.Fatalf("receipt = %+v", receipt.Result)
	}

	// Reconciliation, the way SendXMR's documentation describes it.
	byTxid, err := w.GetTransferByTxid(ctx, receipt.Result.TxHash, nil)
	if err != nil {
		t.Fatalf("get_transfer_by_txid: %v", err)
	}
	if byTxid.Result.Transfer.Txid != receipt.Result.TxHash {
		t.Fatalf("get_transfer_by_txid returned %+v", byTxid.Result.Transfer)
	}
	transfers, err := w.GetTransfers(ctx, wallet.GetTransfersParams{Out: true, Pending: true, Pool: true})
	if err != nil {
		t.Fatalf("get_transfers: %v", err)
	}
	found := false
	for _, tr := range append(transfers.Result.Pending, transfers.Result.Out...) {
		for _, dest := range tr.Destinations {
			if tr.Txid == receipt.Result.TxHash && dest.Address == address && dest.Amount == coin {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("transfer %s not found by destination and amount in %+v", receipt.Result.TxHash, transfers.Result)
	}

	// Rejections are definitive JSON-RPC errors, never ambiguous.
	var rpcErr *wallet.RPCError
	_, err = w.SendXMR(ctx, transferTo(1_000_000*coin))
	if !errors.As(err, &rpcErr) || errors.Is(err, wallet.ErrAmbiguousBroadcast) {
		t.Errorf("overspend: err = %v, want a non-ambiguous *RPCError", err)
	}
	withPaymentID := transferTo(coin)
	paymentID := strings.Repeat("ab", 32)
	withPaymentID.PaymentID = &paymentID
	_, err = w.SendXMR(ctx, withPaymentID)
	if !errors.As(err, &rpcErr) || errors.Is(err, wallet.ErrAmbiguousBroadcast) {
		t.Errorf("payment ID: err = %v, want a non-ambiguous *RPCError", err)
	}
	if _, err := w.GetTransferByTxid(ctx, strings.Repeat("cd", 32), nil); !errors.As(err, &rpcErr) {
		t.Errorf("unknown txid: err = %v, want *RPCError", err)
	}

	if err := w.SaveWalletState(ctx); err != nil {
		t.Errorf("store: %v", err)
	}
	if err := mine(1); err != nil { // confirm the transfer, clear the pool
		t.Fatal(err)
	}
}

// A block with 128 or more transactions is where the transaction count stops
// fitting in one varint byte. Build one for real and have monerod accept it.
func TestBlockWithManyTransactions(t *testing.T) {
	ctx := context.Background()
	const want = 135
	for i := 0; i < want; i++ {
		if _, err := w.SendXMR(ctx, transferTo(coin/100)); err != nil {
			t.Fatalf("transfer %d of %d: %v", i+1, want, err)
		}
	}
	bt, err := d.GetBlockTemplate(ctx, address, 60)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(bt.Template.TxnHashes); n < 128 {
		t.Fatalf("template holds %d transactions, need at least 128 to cross the varint boundary", n)
	}
	checkTemplate(t, bt)
	tip := submit(t, bt)
	t.Logf("monerod accepted block %s with %d transactions", tip.Hash, tip.NumTxes)
	if err := rpc(walletURL, "refresh", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
}
