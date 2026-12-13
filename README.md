# go-xmr-lib

Go library for Monero pool software: block template handling, address
validation, RandomX hash verification through
[randomx-service](https://github.com/Jagtech-Services/randomx-service), and JSON-RPC
clients for `monerod` and `monero-wallet-rpc`.

```
go get github.com/Jagtech-Services/go-xmr-lib
```

## Packages

| Package | What it does |
|---|---|
| `support` | Parse a block template blob, build the hashing blob and block ID, validate addresses |
| `support/serialization` | The block, miner transaction and `tx_extra` structures behind `support` |
| `support/base58`, `support/crypto` | Monero base58, Keccak and the transaction tree hash |
| `support/pool` | Protobuf and JSON messages shared between pool components |
| `hashValidation` | `RXVerifier`, an HTTP client for randomx-service |
| `daemon` | `monerod` JSON-RPC client |
| `wallet` | `monero-wallet-rpc` JSON-RPC client |

## Block templates

```go
block, err := support.ParseBlockFromTemplateBlob(templateHex) // untrusted input: errors, never panics
err = block.MinerTxn.Extra.UpdateNonce(extraNonce)            // fill the reserved space
hashingBlob, _ := support.GetBlockHashingBlob(block)          // what miners hash
blockID, _ := support.GetBlockID(block)
submitHex := hex.EncodeToString(block.GetBlob())              // what submit_block takes
```

A parsed template serializes back to the exact bytes it came from. Layouts the
package cannot reproduce (more than one miner input, an unknown output type)
are refused with `support.ErrUnsupportedBlock` rather than guessed at.

`BlockHeader.Nonce` holds the four nonce bytes read big-endian, which is the
byte-swap of the number Monero reports; see its doc comment before setting it
from a number.

## RandomX verification

```go
v := hashValidation.NewRXVerifier("http://127.0.0.1:39093")
if err := v.CheckAlgorithm(ctx, hashValidation.AlgorithmRX0); err != nil { /* wrong daemon */ }
hash, err := v.HashWithContext(ctx, hashingBlob, seed)
```

Across the RandomX v2 fork, one verifier and one daemon serve both variants.
Pick the variant per share from the block it was mined for:

```go
v := hashValidation.NewRXVerifier("http://127.0.0.1:39093")
info, err := v.InfoWithContext(ctx)
if err != nil || !info.Supports(hashValidation.AlgorithmRX2) { /* daemon too old for the fork */ }
v.AdoptSeedSlots(ctx) // remember as many seeds as the daemon holds

algorithm := hashValidation.AlgorithmRX0
if block.MajorVersion >= rxV2MajorVersion {
	algorithm = hashValidation.AlgorithmRX2
}
hash, err := v.HashAlgorithmWithContext(ctx, algorithm, hashingBlob, seed)
```

- An error never means "invalid share". `ErrInvalidBody`, `ErrPayloadTooLarge`
  and `ErrBadHeader` mean the request was refused; everything else is an
  infrastructure failure. `errors.As` to `*StatusError` gives the HTTP status.
- The verifier pushes a seed the first time it is used, and again (once) if
  the daemon answers 403 or 422 for it. Upstream randomx-service holds one
  seed, so alternating between two rebuilds the dataset every time. The
  [Jagtech fork](https://github.com/Jagtech-Services/randomx-service) holds
  several (`-seeds`, default 3); tell the verifier with `SetSeedSlots` or
  `AdoptSeedSlots` and it stops re-sending seeds the daemon still has.
- `rx/0` is RandomX v1 and `rx/2` is RandomX v2; there is no `rx/1`. Both use
  the same seed, cache and dataset. `HashAlgorithmWithContext` (or
  `SetAlgorithm` for `HashWithContext`) asks for a variant with the
  `RandomX-Algorithm` header and requires the daemon to confirm it in the
  response, which the fork does from v1.1.0. A daemon that ignores the header
  gets `ErrAlgorithmMismatch` instead of having its rx/0 hash taken for rx/2.
  With no variant chosen, nothing is sent and the daemon's default applies,
  exactly as before.
- `HashWithContext` returns the raw RandomX hash. `hashValidation.Commitment`
  computes the RandomX commitment for chains that compare that against the
  difficulty. It takes the 32 raw hash bytes and returns
  `ErrInvalidHashLength` for anything else, such as the hash's hex text.

## Daemon and wallet

```go
d := daemon.NewClient("http://127.0.0.1:18081/json_rpc")
tmpl, err := d.GetBlockTemplate(ctx, address, 60)
err = d.SubmitBlock(ctx, submitHex)

w := wallet.NewClient("http://127.0.0.1:18083/json_rpc")
receipt, err := w.SendXMR(ctx, transfer)
```

JSON-RPC errors come back as `*RPCError` (with the code), non-2xx responses as
`*HTTPError`. The package-level functions (`daemon.GetBlockTemplate`,
`wallet.SendXMR`, ...) do the same against the endpoint in the `MONERO_DAEMON`
/ `MONERO_WALLET` environment variable.

`SendXMR` moves money. If `errors.Is(err, wallet.ErrAmbiguousBroadcast)`, the
transfer may have gone out: reconcile with `GetTransfers` (match destination
and amount) before retrying.

## Tests

```
go test -race ./...
```

Three tests talk to real services and skip when there is none to talk to:
`MONERO_DAEMON`, `MONERO_WALLET`, and `RANDOMX_SERVICE_ADDR` (which runs the
RandomX reference vectors for the daemon's default variant and for every
variant it offers per request; it reseeds the daemon, so do not aim it at
production).

The `integration` package runs the library against real services: monerod in
regtest mode, monero-wallet-rpc and randomx-service (the fork, built from the
commit pinned in `.github/workflows/test.yml`, in cache-only mode). CI starts
them fresh for every run. To run it locally, start the stack and point the tests at it:

```
MONERO_BIN=/path/to/monero RANDOMX_SERVICE_BIN=/path/to/randomx-service ./integration/stack.sh &
go test -tags integration ./integration
```

`support/pool/main.pb.go` is generated:

```
cd support/pool && protoc -I. --go_out=. --go_opt=paths=source_relative main.proto
```
