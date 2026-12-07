// Package integration holds tests that run the library against real services:
// monerod in regtest mode, monero-wallet-rpc and randomx-service. They are
// built only with the "integration" tag:
//
//	./integration/stack.sh &          # see the script for what it needs
//	go test -tags integration ./integration
//
// The endpoints come from MONERO_DAEMON, MONERO_WALLET and
// RANDOMX_SERVICE_ADDR, defaulting to the ports stack.sh uses. The tests mine
// blocks, move funds and reseed the RandomX service, so only ever point them
// at a throwaway stack.
package integration
