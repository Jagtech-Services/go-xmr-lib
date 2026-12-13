// Package daemon is a client for monerod's JSON-RPC interface.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/Jagtech-Services/go-xmr-lib/internal/httpclient"
	"github.com/Jagtech-Services/go-xmr-lib/internal/jsonrpc"
	"github.com/Jagtech-Services/go-xmr-lib/support"
	"github.com/Jagtech-Services/go-xmr-lib/support/serialization"
)

// DaemonHTTPClient is the *http.Client used by the package-level functions and
// by any Client whose HTTPClient is nil. It is exported so callers can replace
// it (e.g. to change the timeout or transport); http.DefaultClient has no
// timeout at all.
//
// It does not follow redirects: monerod never sends one, so a 3xx comes from
// something in between and is returned as an *HTTPError. A replacement should
// keep that (set CheckRedirect to return http.ErrUseLastResponse); with Go's
// default policy a 307 or 308 re-sends the call to whatever host it names.
var DaemonHTTPClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: httpclient.RefuseRedirects}

// RPCError is a JSON-RPC error object returned by monerod, for example for an
// unknown block hash. Retrieve it with errors.As to read the code.
type RPCError = jsonrpc.Error

// HTTPError is a response from monerod with a non-2xx status.
type HTTPError = jsonrpc.HTTPError

// ErrNoEndpoint is returned when no daemon URL is configured.
var ErrNoEndpoint = jsonrpc.ErrNoEndpoint

// ErrStatus is returned (wrapped) when monerod answers a call with a result
// whose status is not "OK", for example "BUSY" while it is syncing.
var ErrStatus = errors.New("daemon returned a non-OK status")

// Client talks to one monerod JSON-RPC endpoint. It is safe for concurrent use.
type Client struct {
	// URL is the JSON-RPC endpoint, e.g. "http://127.0.0.1:18081/json_rpc".
	URL string
	// HTTPClient is the client to use; nil means DaemonHTTPClient. It is
	// used as given and never modified, so its redirect policy applies: Go's
	// default follows up to 10 redirects, re-sending the call (307, 308) to
	// whatever host a redirect names or turning it into a GET (301, 302,
	// 303). monerod never redirects; set CheckRedirect to return
	// http.ErrUseLastResponse, as DaemonHTTPClient does, to get any 3xx back
	// as an *HTTPError instead.
	HTTPClient *http.Client
}

// NewClient returns a Client for the JSON-RPC endpoint at url.
func NewClient(url string) *Client {
	return &Client{URL: url}
}

// envClient is the Client behind the package-level functions: the endpoint in
// the MONERO_DAEMON environment variable, read on every call.
func envClient() *Client {
	return &Client{URL: os.Getenv("MONERO_DAEMON")}
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	hc := c.HTTPClient
	if hc == nil {
		hc = DaemonHTTPClient
	}
	return jsonrpc.Call(ctx, hc, "xmr daemon rpc", c.URL, method, params, out)
}

func checkStatus(method, status string) error {
	if status != "OK" {
		return fmt.Errorf("xmr daemon rpc: %s: %w: %q", method, ErrStatus, status)
	}
	return nil
}

func (c *Client) blockHeader(ctx context.Context, method string, params any) (BlockHeader, error) {
	resp := BlockHeaderResponse{}
	if err := c.call(ctx, method, params, &resp); err != nil {
		return BlockHeader{}, err
	}
	if err := checkStatus(method, resp.Result.Status); err != nil {
		return BlockHeader{}, err
	}
	return resp.Result.BlockHeader, nil
}

// GetBlockHeaderByHash calls get_block_header_by_hash. An unknown hash returns
// an *RPCError.
func (c *Client) GetBlockHeaderByHash(ctx context.Context, hash string) (BlockHeader, error) {
	return c.blockHeader(ctx, "get_block_header_by_hash", map[string]any{"hash": hash})
}

// GetBlockHeaderByHeight calls get_block_header_by_height. A height above the
// chain tip returns an *RPCError.
func (c *Client) GetBlockHeaderByHeight(ctx context.Context, height uint64) (BlockHeader, error) {
	return c.blockHeader(ctx, "get_block_header_by_height", map[string]any{"height": height})
}

// GetLastBlockHeader calls get_last_block_header.
func (c *Client) GetLastBlockHeader(ctx context.Context) (BlockHeader, error) {
	return c.blockHeader(ctx, "get_last_block_header", nil)
}

// GetBlockTemplate calls get_block_template for a template paying address,
// with reserve bytes of extra nonce, and parses the returned blob.
//
// If the blob uses a layout package support cannot parse, the error wraps
// support.ErrUnsupportedBlock and the returned BlockTemplate still carries
// everything the daemon sent (RawTemplate, SeedHash, NextSeedHash, Height,
// Difficulty, ...) except Template, which is the zero value. That is the case
// for every Monero v17 (FCMP++ and Carrot) template, so from that hard fork
// on the caller can still read the seeds and hand RawTemplate to a parser
// that understands it. On any other error the BlockTemplate is the zero
// value.
func (c *Client) GetBlockTemplate(ctx context.Context, address string, reserve int) (BlockTemplate, error) {
	const method = "get_block_template"
	resp := BlockTemplateResponse{}
	err := c.call(ctx, method, map[string]any{"wallet_address": address, "reserve_size": reserve}, &resp)
	if err != nil {
		return BlockTemplate{}, err
	}
	if err = checkStatus(method, resp.Result.Status); err != nil {
		return BlockTemplate{}, err
	}
	bt := BlockTemplate{
		SeedHash:       resp.Result.SeedHash,
		NextSeedHash:   resp.Result.NextSeedHash,
		SeedHeight:     resp.Result.SeedHeight,
		Difficulty:     resp.Result.Difficulty,
		Height:         resp.Result.Height,
		RawTemplate:    resp.Result.BlocktemplateBlob,
		ReservedOffset: resp.Result.ReservedOffset,
		RawResponse:    resp,
	}
	if bt.Template, err = support.ParseBlockFromTemplateBlob(resp.Result.BlocktemplateBlob); err != nil {
		err = fmt.Errorf("xmr daemon rpc: %s: parsing blocktemplate_blob: %w", method, err)
		if errors.Is(err, support.ErrUnsupportedBlock) {
			bt.Template = serialization.Block{}
			return bt, err
		}
		return BlockTemplate{}, err
	}
	return bt, nil
}

// SubmitBlock calls submit_block with one block blob, hex encoded. A block the
// daemon rejects returns an *RPCError.
func (c *Client) SubmitBlock(ctx context.Context, blockBlobHex string) error {
	const method = "submit_block"
	resp := SubmitBlockResponse{}
	if err := c.call(ctx, method, []string{blockBlobHex}, &resp); err != nil {
		return err
	}
	return checkStatus(method, resp.Result.Status)
}

// GetBlockHeaderByHash calls Client.GetBlockHeaderByHash on the daemon named
// by the MONERO_DAEMON environment variable.
func GetBlockHeaderByHash(ctx context.Context, hash string) (BlockHeader, error) {
	return envClient().GetBlockHeaderByHash(ctx, hash)
}

// GetBlockHeaderByHeight calls Client.GetBlockHeaderByHeight on the daemon
// named by the MONERO_DAEMON environment variable. A negative id is an error.
func GetBlockHeaderByHeight(ctx context.Context, id int) (BlockHeader, error) {
	if id < 0 {
		return BlockHeader{}, fmt.Errorf("xmr daemon rpc: get_block_header_by_height: negative height %d", id)
	}
	return envClient().GetBlockHeaderByHeight(ctx, uint64(id))
}

// GetLastBlockHeader calls Client.GetLastBlockHeader on the daemon named by
// the MONERO_DAEMON environment variable.
func GetLastBlockHeader(ctx context.Context) (BlockHeader, error) {
	return envClient().GetLastBlockHeader(ctx)
}

// GetBlockTemplate calls Client.GetBlockTemplate on the daemon named by the
// MONERO_DAEMON environment variable.
func GetBlockTemplate(ctx context.Context, address string, reserve int) (BlockTemplate, error) {
	return envClient().GetBlockTemplate(ctx, address, reserve)
}

// SubmitBlock calls Client.SubmitBlock on the daemon named by the
// MONERO_DAEMON environment variable.
func SubmitBlock(ctx context.Context, blockBlobHex string) error {
	return envClient().SubmitBlock(ctx, blockBlobHex)
}
