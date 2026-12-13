#!/usr/bin/env bash
# Runs the services the integration tests talk to, in the foreground, until it
# is interrupted or one of them exits:
#
#   monerod            regtest, offline, fixed difficulty 1 (no sync, mines on demand)
#   monero-wallet-rpc  pointed at that monerod
#   randomx-service    for RandomX hashing, cache-only (no 2 GiB datasets)
#
# Nothing is kept between runs: all state lives in a fresh temporary directory.
#
#   MONERO_BIN           directory holding monerod and monero-wallet-rpc
#   RANDOMX_SERVICE_BIN  path to the randomx-service binary; the Jagtech fork
#                        (github.com/Jagtech-Services/randomx-service) for the
#                        rx/2 and seed slot coverage, though upstream works too
#   RANDOMX_FLAGS        RandomX flags for it (default 10: JIT and hardware AES,
#                        without the full dataset or large pages)
#
# The ports below are what `go test -tags integration ./integration` expects by
# default; override them here and in the matching test environment variables.
set -euo pipefail

: "${MONERO_BIN:?set MONERO_BIN to the directory holding monerod and monero-wallet-rpc}"
: "${RANDOMX_SERVICE_BIN:?set RANDOMX_SERVICE_BIN to the randomx-service binary}"
DAEMON_PORT=${DAEMON_PORT:-28081}
WALLET_PORT=${WALLET_PORT:-28083}
RANDOMX_PORT=${RANDOMX_PORT:-39093}
RANDOMX_FLAGS=${RANDOMX_FLAGS:-10}

state=$(mktemp -d)
mkdir "$state/chain" "$state/wallets"
cleanup() {
	kill $(jobs -p) 2>/dev/null || true
	wait 2>/dev/null || true
	rm -rf "$state"
}
trap cleanup EXIT

# Flags follow monero's own functional tests (tests/functional_tests).
"$MONERO_BIN/monerod" --regtest --offline --fixed-difficulty 1 \
	--data-dir "$state/chain" --non-interactive --no-zmq --no-igd \
	--disable-dns-checkpoints --check-updates disabled --rpc-ssl disabled \
	--rpc-bind-ip 127.0.0.1 --rpc-bind-port "$DAEMON_PORT" \
	--p2p-bind-ip 127.0.0.1 --p2p-bind-port $((DAEMON_PORT - 1)) &

"$MONERO_BIN/monero-wallet-rpc" --daemon-address "127.0.0.1:$DAEMON_PORT" \
	--daemon-ssl disabled --rpc-ssl disabled --allow-mismatched-daemon-version \
	--rpc-bind-ip 127.0.0.1 --rpc-bind-port "$WALLET_PORT" --disable-rpc-login \
	--wallet-dir "$state/wallets" --log-file "$state/wallet-rpc.log" &

# Cache-only on purpose, to keep the job's memory and time small: the default
# full-memory mode needs a 2 GiB dataset per seed slot (the fork's -seeds
# defaults to 3) and rebuilds one for every new seed. That is not a limit of
# the library: POST /seed is bounded by the verifier's SeedTimeout (2 minutes
# by default), not by its 10 second request timeout. Full-memory mode is not
# exercised here.
"$RANDOMX_SERVICE_BIN" -host 127.0.0.1 -port "$RANDOMX_PORT" -threads 2 -flags "$RANDOMX_FLAGS" &

# Stop everything as soon as any one of them exits.
wait -n
