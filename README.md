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

`support` implements Monero's block layout for major versions 1 to 16.
Version 17 (FCMP++ and Carrot, the hard fork that also brings RandomX v2) is
not supported yet: its miner output is a Carrot output, and its blocks carry
the FCMP++ tree layer count and tree root after the transaction hashes, which
also enter the hashing blob. `ParseBlockFromTemplateBlob` refuses a v17
template with `ErrUnsupportedBlock` rather than produce a wrong hashing blob.

`BlockHeader.Nonce` holds the four nonce bytes read big-endian, which is the
byte-swap of the number Monero reports; see its doc comment before setting it
from a number.

## Addresses

```go
ok, err := support.IsValidMainnet(address) // also IsValidTestnet and IsValidStagenet
```

- `true, nil`: a standard address, subaddress or integrated address of that
  network, with two public keys Monero accepts.
- `false, nil`: a well-formed address, but of another network; try the next
  check.
- `false` and an error: not an address (text that is not Monero base58,
  `ErrInvalidAddressLength` for one that is too short, `ErrInvalidChecksum`),
  or `ErrInvalidAddressKey` for an address of that network that Monero
  refuses because of its keys.

Both the spend key and the view key must be the canonical encoding of a point
on the curve, must not be the identity, and must be in the prime-order
subgroup. Those are the rules of monerod and monero-wallet-rpc from v0.18.5.3
(older versions apply only the first). monerod refuses a block template for
an address that breaks them, and monero-wallet-rpc refuses a whole transfer if
one destination does, so reject such an address when a miner or an operator
enters it. `ValidateAddress` applies the same rules for a prefix you pass.

## RandomX verification

```go
v := hashValidation.NewRXVerifier("http://127.0.0.1:39093")
if err := v.CheckAlgorithm(ctx, hashValidation.AlgorithmRX0); err != nil { /* wrong daemon */ }
hash, err := v.HashWithContext(ctx, hashingBlob, seed) // seed: the 32 bytes of seed_hash, hex-decoded
```

- An error never means "invalid share". `ErrInvalidBody`, `ErrPayloadTooLarge`
  and `ErrBadHeader` mean the request was refused; everything else is an
  infrastructure failure. `errors.As` to `*StatusError` gives the HTTP status.
- The verifier pushes a seed the first time it is used, and again (once) if
  the daemon answers 403 or 422 for it. A verifier makes one push at a
  time. Calls that queued while a push of their seed was under way, or
  before it started, share its outcome: if it succeeds they go on to hash,
  and if it fails they return its error instead of sending the seed again.
  A push that ended because its own caller's context was done is not
  shared, and a call that queues after a failure pushes again. A call can
  also wait for the pushes of other seeds queued before it, each bounded by
  `SeedTimeout`, so give `HashWithContext` a deadline to bound the whole
  call.
- Upstream randomx-service holds one seed, so alternating between two
  rebuilds the dataset every time. The
  [Jagtech fork](https://github.com/Jagtech-Services/randomx-service) holds
  several (`-seeds`, default 3); tell the verifier with `SetSeedSlots` or
  `AdoptSeedSlots` and it stops re-sending seeds the daemon still has.
- A `POST /seed` can take far longer than a hash, so it has its own bound,
  `SeedTimeout`: `DefaultRXVerifierSeedTimeout` (2 minutes), or the
  constructor's timeout if that is longer. `SetSeedTimeout` changes it. The
  constructor's timeout bounds `/hash` and `/info`.
- `rx/0` is RandomX v1 and `rx/2` is RandomX v2; there is no `rx/1`. Both use
  the same seed, cache and dataset. `HashAlgorithmWithContext` (or
  `SetAlgorithm` for `HashWithContext`) asks for a variant with the
  `RandomX-Algorithm` header and requires the daemon to confirm it in the
  response, which the fork does from v1.1.0. A daemon that ignores the header
  gets `ErrAlgorithmMismatch` instead of having its rx/0 hash taken for rx/2.
- With no variant chosen, no header is sent and the daemon's default applies.
  The verifier remembers the variant of the first answer (`ObservedAlgorithm`):
  its `RandomX-Algorithm` header, or rx/0 if it has none, because every
  randomx-service that does not send the header (upstream, and the fork
  before v1.1.0) computes only rx/0. Every later answer for another variant
  fails with `ErrAlgorithmMismatch`, so a daemon restarted with a different
  `-algo` cannot slip in hashes of the wrong variant. `SetAlgorithm` clears
  what was remembered.
- Rolling randomx-service back to a build without the header, or upgrading
  from one to the fork with its default `-algo rx/0`, is therefore not a
  change. Switching a daemon's default between rx/0 and rx/2 is, and so is
  rolling back to a build without the header from a daemon that defaulted
  to rx/2: every default-mode hash then fails until `SetAlgorithm("")` is
  called or the process restarts.
- `InfoWithContext` returns what the daemon reports about itself in
  `GET /info`. From 1.2.0 the fork adds what a pool wants to watch:
  `Mode` (`ModeFullMemory`, or `ModeLight` when it runs or fell back to
  cache-only hashing, which is several times slower), `Slots` (every seed
  slot with its state and seed), `Builds` and `LastBuildMs` (seed loads done
  and how long the last one took), `QueuedHashes` (requests waiting for a
  hash worker), `AbandonedRequests` (requests dropped because their client
  had gone away), `Flags`, `Build` and `RandomX`. For a daemon that does not
  report them (upstream, and the fork up to 1.1.0) these fields are empty;
  `Build` is never empty for one that does. Leave more than 5 seconds
  between polls of a randomx-service up to 1.1.0: the verifier keeps its
  connection open, and such a daemon closes it only after 5 seconds without
  a request and loads no seed while another connection is open (see
  [Pre-warming the next seed](#pre-warming-the-next-seed)).
- Connections are kept alive and reused. randomx-service closes one that has
  had no request for 5 seconds, and a request can be sent on it at that very
  moment. The verifier marks `/hash` and `/seed` as safe to repeat (both
  are; nothing extra is sent), so `net/http` sends such a request again on
  another connection instead of failing it. This is done per request, so it
  also holds for an `*http.Transport` passed to `NewRXVerifierWithTransport`.
- The verifier does not follow HTTP redirects; a 3xx is an `ErrInvalidResponse`.

### Across the RandomX v2 fork

One verifier and one fork daemon serve both variants. Pick the variant per
share from the major version of the block it was mined for:

```go
// Provisional: monero-project/monero PR #10038 switches the proof of work to
// RandomX v2, with the commitment below, at hard fork version 17. The PR is
// not merged yet (December 2026); check this value against the Monero release
// before relying on it.
const rxV2MajorVersion = 17

v := hashValidation.NewRXVerifier("http://127.0.0.1:39093")
info, err := v.InfoWithContext(ctx)
if err != nil || !info.Supports(hashValidation.AlgorithmRX2) { /* daemon too old for the fork */ }
if _, err := v.AdoptSeedSlots(ctx); err != nil { /* remember as many seeds as the daemon holds */ }

algorithm := hashValidation.AlgorithmRX0
if majorVersion >= rxV2MajorVersion {
	algorithm = hashValidation.AlgorithmRX2
}
raw, err := v.HashAlgorithmWithContext(ctx, algorithm, hashingBlob, seed)
if err != nil { /* infrastructure failure, not an invalid share */ }
pow := raw
if majorVersion >= rxV2MajorVersion {
	c, err := hashValidation.Commitment(hashingBlob, raw)
	if err != nil { /* raw is not 32 bytes */ }
	pow = c[:]
}
// pow is the value to compare with the miner's result and against the
// share and network difficulty.
```

- From v17 Monero compares the **commitment**, `Commitment(hashing_blob, raw
  rx/2 hash)` (Blake2b-256 of the hashing blob followed by the raw hash),
  against the difficulty, not the raw hash. `HashAlgorithmWithContext`
  returns the raw hash; apply `Commitment` to it yourself. `Commitment`
  takes the 32 raw hash bytes and returns `ErrInvalidHashLength` for
  anything else, such as the hash's hex text.
- XMRig names the two the other way round. For rx/2 its share's `result` is
  the commitment, and the `commitment` parameter it sends with it is the raw
  hash. Compare `pow` with `result`.
- `majorVersion` is the major version of the template the job was built
  from. `support` cannot parse a v17 template yet (see
  [Block templates](#block-templates)), so take it from the template blob
  itself: the blob starts with the major version as a varint, which is a
  single byte for every version below 128. For a v17 template
  `daemon.GetBlockTemplate` returns an error wrapping
  `support.ErrUnsupportedBlock`, with `Template` empty but `RawTemplate`,
  `SeedHash` and `NextSeedHash` filled in.
- The v17 rules come from PR #10038, and Monero's fcmp++-stage beta
  (v0.19.0.0-beta.3.1) implements the same. The PR was still open in
  December 2026, and the rules may change before it merges.

### Pre-warming the next seed

Loading a new seed takes a while: a full-memory daemon builds a new dataset.
Push the next epoch's seed as soon as `get_block_template` reports it
(`next_seed_hash`, `daemon.BlockTemplate.NextSeedHash`, empty until the daemon
knows it), so that the daemon holds the current and the next seed when the
epoch changes:

```go
tmpl, err := d.GetBlockTemplate(ctx, address, 60)
if err != nil && !errors.Is(err, support.ErrUnsupportedBlock) { /* no template */ }
// From v17 err wraps support.ErrUnsupportedBlock: tmpl.Template is empty,
// but the seeds and RawTemplate are there.
if tmpl.NextSeedHash != "" {
	next, err := hex.DecodeString(tmpl.NextSeedHash)
	if err == nil {
		err = v.NewSeedWithContext(ctx, next) // nothing is sent once it has been pushed
	}
	if err != nil { /* log it; the epoch change will push the seed anyway */ }
}
```

- Both sides need room for both seeds. The daemon must be the fork with
  `-seeds` of at least 2 (at least 2 for every seed source, such as each coin,
  that shares it), and the verifier must know it: `AdoptSeedSlots`, or
  `SetSeedSlots(2)` or more. With the default of one slot the verifier forgets
  the current seed when it pushes the next one, and the next share for the
  current seed pushes it again.
- Do not pre-warm against upstream randomx-service: it holds one seed, so the
  push evicts the current one.
- The call waits for the daemon to answer the push, which can take as long
  as loading the seed (bounded by `ctx` and `SeedTimeout`), so make it off
  the share path, for example in its own goroutine. On the verifier's side,
  hashing with the seeds it already holds does not wait for it.
- What the daemon does while it loads the seed depends on its version. From
  1.2.0 the fork keeps hashing with the seeds it holds. It answers a hash
  for the seed being loaded with 422 at once, and the verifier then pushes
  that seed, which joins the load, and retries the hash once, so that call
  waits for the load (bounded by `ctx` and `SeedTimeout`).
- Pre-warm only against the fork from 1.2.0. Up to 1.1.0, randomx-service
  starts a load only once every other connection to it has ended: its
  client closed it, it had no request for 5 seconds, or it reached its limit
  of requests (5000 in the fork, 5 upstream). Until then the daemon answers
  requests on the connections that are open, and from the push until the
  load is done it answers none on a new connection. A pool that keeps
  hashing with the current seed therefore holds off the load of the next
  one. The push waits, up to `SeedTimeout`, and giving up on it does not
  withdraw it; a hash that needs a new connection meanwhile waits too, and
  fails after the 10 second `/hash` timeout. At the epoch change itself
  every share needs the new seed and waits for the push, so the pool's
  connections fall idle, the load starts about 5 seconds later and takes
  about 15 to 30 seconds in full memory. Another client that keeps a
  connection in use (a pool with another seed, or a monitor that polls
  `/info`) holds off that load as well.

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
/ `MONERO_WALLET` environment variable. `DaemonHTTPClient` and
`WalletHTTPClient`, the default clients, do not follow HTTP redirects; a
client you set in `HTTPClient` is used as given.

`GetBlockTemplate` parses the blob with `support`, so it returns an error
wrapping `support.ErrUnsupportedBlock` for every v17 template until `support`
implements that layout. The returned `BlockTemplate` then still carries what
the daemon sent (`RawTemplate`, `SeedHash`, `NextSeedHash`, `Height`,
`Difficulty`, ...), with `Template` empty. On any other error it is empty.

`SendXMR` moves money. If `errors.Is(err, wallet.ErrAmbiguousBroadcast)`, the
transfer may have gone out: reconcile with `GetTransfers` (match destination
and amount) before retrying.

- Only failures known to come before the wallet handed the transaction to
  monerod are definitive: the request was never sent or the connection never
  established, an HTTP status that means the request never reached
  monero-wallet-rpc's handler (400, 401, 403, 404, 405, 407, 411, 413, 414,
  431), or a JSON-RPC error code that monero-wallet-rpc raises only before it
  commits (such as -17, not enough money; the list is on
  `transferRefusedCodes` in `wallet/errors.go`).
- Everything else is ambiguous: the JSON-RPC errors -38, -4 and -1 (which
  can come after the transaction was sent), any other HTTP status, a
  timeout, a dropped connection and an unreadable answer.
- `SendXMR` never follows a redirect, even with your own `HTTPClient`; a 3xx
  is ambiguous.
- A success answer must carry the transaction hash; one without it is
  ambiguous (`ErrNoTxHash`). A watch-only or multisig wallet answers with a
  transaction set to sign instead of broadcasting, and `SendXMR` returns
  `ErrNotRelayed` with the set in the receipt.
- All of this holds only if nothing between your code and
  monero-wallet-rpc retries or replays the transfer request: not your
  `HTTPClient`'s transport, and not a reverse proxy, service mesh, sidecar
  or load balancer (Envoy or Istio with a retry policy such as `retry_on`
  with `per_try_timeout`, nginx with `proxy_next_upstream ...
  non_idempotent`). `SendXMR` classifies the one answer it gets. If an
  earlier copy of the request was relayed, the retry is refused with -16,
  -17 or -37 because the funds are now locked, which looks definitive, or
  it pays a second time and is reported as one success. Disable retries
  for the wallet's endpoint; behind a layer that retries, no outcome is
  definitive. `SendXMR` and `WalletHTTPClient` never resend a request that
  may have been delivered.

## Rolling out 1.2.0 with randomx-service

What a pool on go-xmr-lib 1.1.x sees from the
[Jagtech fork](https://github.com/Jagtech-Services/randomx-service) of
randomx-service, versions 1.1.0 and 1.2.0, and the order to upgrade in.

A 1.1.x verifier remembers one seed. It pushes a seed that differs from the
one it remembers, and pushes the remembered one again when a hash is
answered 403. A 422 (the daemon does not hold the seed) is returned as an
error, and nothing is pushed. Every request, a push included, ends after
the verifier's timeout, 10 seconds by default. Both fork versions answer 403
only until they have loaded their first seed since they started, and 422
from then on for a seed they do not hold. So a 1.1.x verifier sees:

| Event | Fork 1.1.0 | Fork 1.2.0 |
| --- | --- | --- |
| The daemon was restarted | A verifier that hashes before the first seed is pushed gets 403, pushes its seed and recovers. A verifier with another seed that hashes later gets 422 for every hash. | The same, except that a hash that arrives while the first seed is being loaded gets 403 too. |
| Its seed was evicted, because other clients used `-seeds` other seeds | 422 for every hash. | The same. |
| Epoch change: it pushes the new seed | The load starts once every other connection to the daemon has ended (see [Pre-warming the next seed](#pre-warming-the-next-seed)). From the first push until the seed is loaded (full memory: about 15 to 30 seconds) no request on a new connection is answered. Pushes and hashes that wait longer than 10 seconds fail with a timeout. | Hashes with the seeds already held go on. Pushes of the new seed fail with a timeout after 10 seconds each until the seed is loaded (full memory: about 15 to 30 seconds on an idle machine, a few minutes under full hashing load), and so do the shares that need it. |

The 422 state ends only when the verifier's seed changes, at the next epoch
of its chain (up to about 2.8 days on Monero), or when its process is
restarted. A randomx-service shared by 1.1.x pools with different seeds
(other chains or networks) must therefore not be restarted or replaced on
its own: the pool that hashes first recovers, and each of the others fails
every share with `seed in the hashing daemon does not match provided seed`.
An eviction does the same to the pool whose seed it was.

A 1.2.0 verifier pushes its seed again on a 422 as on a 403 and retries the
hash once, so it recovers from a restart and from an eviction by itself,
with either fork version. Its pushes are bounded by `SeedTimeout` (2
minutes), not by the 10 seconds.

The order:

1. Move every pool process that uses a randomx-service to go-xmr-lib 1.2.0.
   It works with the fork's 1.1.0, so this needs no change to the service.
2. Then, or together with step 1 but not before it, replace that
   randomx-service with the fork's 1.2.0. Each verifier pushes its seed
   again with its next hash, and that call waits for the seed to be loaded.
3. Only now pre-warm the next seed (see
   [Pre-warming the next seed](#pre-warming-the-next-seed)). Under full
   hashing load the fork's 1.2.0 can take longer to load a full-memory seed
   than `SeedTimeout`. A push that times out does not stop the load, and a
   later push of that seed waits for the same load; pre-warming keeps all of
   it off the share path.

If a 1.1.x pool has to stay on a shared randomx-service, restart its
processes right after every restart of that service.

A pool's own retries do not replace this order. A pool that tries a hash
up to three times, 50 and 100 milliseconds apart, on any error outlasts a
dropped connection. It does not outlast the 422 state of a 1.1.x verifier or
a seed load. With 1.1.x an answer the library does not know, such as a 500,
comes back as no hash and no error, and a caller that does not check for
the missing hash counts the share as invalid. With 1.2.0 every answer other
than a hash is an error, so such a caller retries it instead. An attempt
that finds the seed missing pushes it and waits for the load, for up to
`SeedTimeout` per push; `Hash` adds no deadline of its own, `HashWithContext`
takes one.

## Upgrading from 1.1.x

Source-incompatible changes (from `gorelease -base=v1.1.0`):

- `daemon`: the difficulty, cumulative difficulty and reward fields are
  `uint64` (they were `int` or `int64`, which cannot decode values of 2^63
  and above): `BlockHeader.CumulativeDifficulty`, `CumulativeDifficultyTop64`,
  `Difficulty`, `DifficultyTop64` and `Reward`; `BlockTemplate.Difficulty`;
  `BlockTemplateResponse.Result.Difficulty`, `DifficultyTop64` and
  `ExpectedReward`. `GenericParamsRequest.Params` is `any` (it was `string`).
- `wallet`: the amount and fee fields are `uint64` (they were `int64`):
  `XMRPayment.Amount`, `XMRTransferDestination.Amount`,
  `XMRTransferInfo.Amount`, `Amounts`, `Fee` and `UnlockTime`, and
  `XMRTransferReceipt.Result.Amount` and `Fee`.
- `hashValidation`: `ValidatorInfo` gained slice fields, so it can no longer
  be compared with `==`.

Code that assigns these fields to variables of the old types needs a
conversion. The signatures of `NewRXVerifier`, `Hash`, `HashWithContext`,
`NewSeed`, `Info`, `ParseBlockFromTemplateBlob`, `GetBlockHashingBlob`,
`GetBlockID`, `IsValidMainnet` and `IsValidTestnet` are unchanged.

Behaviour changes:

- `hashValidation`
  - Every non-200 answer is an error, a `*StatusError` wrapping one of the
    sentinel errors. 1.1.x returned a nil hash and a nil error for statuses
    such as 500, which looked like an invalid share. A 200 body must be
    exactly 64 hex digits.
  - A 422 (the daemon does not hold the seed) pushes the seed again and
    retries once, as a 403 already did. A verifier makes one push at a
    time, and calls queued for a push of the same seed share its outcome,
    a failure included. An empty seed returns `ErrEmptySeed` without a
    request.
  - `POST /seed` is bounded by `SeedTimeout` (2 minutes, or the
    constructor's timeout if that is longer) instead of the constructor's
    timeout (10 seconds by default).
  - In default mode the verifier remembers the variant of the first answer
    (an answer without the `RandomX-Algorithm` header counts as rx/0) and
    fails every later answer for another variant with
    `ErrAlgorithmMismatch` (see `ObservedAlgorithm`). Restarting
    randomx-service with a different default variant therefore stops
    default-mode hashing until `SetAlgorithm("")` is called or the process
    restarts; rolling back to a build without the header does not, unless
    the daemon defaulted to rx/2.
  - Redirects are not followed.
  - A `/hash` or `/seed` request sent on a kept-alive connection just as
    randomx-service closes it (after 5 idle seconds) is sent again on
    another connection. 1.1.x returned the transport's error (`EOF`). A
    test server that closes a used connection without answering therefore
    gets the request twice.
  - `Hash`, `NewSeed` and `Info` are deprecated in favour of their
    `WithContext` forms; they still work.
- `support`
  - `ParseBlockFromTemplateBlob` returns an error wrapping `ErrBlobTruncated`
    or `ErrUnsupportedBlock` for input it used to panic on or misparse,
    including v17 templates.
  - Blocks with 128 or more transactions and extra nonces of 128 or more
    bytes serialize correctly, `tx_extra` round-trips byte for byte, and a
    missing nonce field is no longer invented. `UpdateNonce` no longer writes
    into the caller's slice. The MinerGate `tx_extra` tag is 0xDE.
  - Address validation checks the decoded length and the standard and
    integrated lengths. `IsValidMainnet` no longer accepts prefix 0x11,
    `IsValidTestnet` accepts integrated addresses, and `IsValidStagenet` is
    new. Short input returns an error instead of panicking.
  - Address validation checks both public keys as Monero does (see
    [Addresses](#addresses)). An address with a key Monero refuses returns
    `false` and `ErrInvalidAddressKey`; 1.1.x accepted it. That includes
    test fixtures made of arbitrary bytes under a valid prefix and checksum:
    replace them with addresses from a wallet. The check needs
    `filippo.io/edwards25519` (v1.1.1 or later), a new dependency of this
    module.
- `daemon`
  - Parameters are sent as a JSON object; 1.1.x sent a JSON string that
    monerod did not read as parameters.
  - A JSON-RPC error answer returns `*RPCError`, and a status other than
    "OK" returns `ErrStatus`; 1.1.x returned zero values and a nil error.
  - `GetBlockTemplate` returns an error wrapping `ErrBlobTruncated` or
    `ErrUnsupportedBlock` for a blob `support` refuses. With
    `ErrUnsupportedBlock` (every v17 template) the returned template keeps
    the daemon's fields and only `Template` is empty.
  - `DaemonHTTPClient` does not follow redirects.
- `wallet`
  - `SendXMR` reports every failure as `ErrAmbiguousBroadcast` unless it is
    known that nothing was relayed (see above). 1.1.x treated JSON-RPC errors
    and non-2xx statuses as definitive, which could invite a retry that pays
    twice. Check that nothing in front of monero-wallet-rpc retries the
    transfer request (see above).
  - `SendXMR` returns `ErrNotRelayed` for a transaction set to sign and
    `ErrNoTxHash` (ambiguous) for a success answer without a hash; 1.1.x
    reported both as success.
  - JSON-RPC errors are `*RPCError`, and `SaveWalletState` reports them.
  - `PaymentID` is deprecated: monero-wallet-rpc rejects transfers that set
    one, so it cannot be used to reconcile.
  - `WalletHTTPClient` does not follow redirects.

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
