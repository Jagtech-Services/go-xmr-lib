//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Jagtech-Services/go-xmr-lib/daemon"
	"github.com/Jagtech-Services/go-xmr-lib/internal/addrtest"
	"github.com/Jagtech-Services/go-xmr-lib/support"
	"github.com/Jagtech-Services/go-xmr-lib/wallet"
)

// libraryNetwork returns the network whose check accepts address ("" if none
// does) and the error of the check for network want.
func libraryNetwork(address, want string) (accepted string, err error) {
	for network, isValid := range map[string]func(string) (bool, error){
		addrtest.Mainnet:  support.IsValidMainnet,
		addrtest.Testnet:  support.IsValidTestnet,
		addrtest.Stagenet: support.IsValidStagenet,
	} {
		ok, e := isValid(address)
		if ok {
			accepted = network
		}
		if network == want {
			err = e
		}
	}
	return accepted, err
}

// walletVerdict is the answer of monero-wallet-rpc's validate_address, which
// runs the address parser that monerod uses for get_block_template and the
// wallet for every transfer destination.
type walletVerdict struct {
	Valid      bool
	Integrated bool
	Subaddress bool
	Nettype    string
}

func askWallet(t *testing.T, address string) walletVerdict {
	t.Helper()
	var v walletVerdict
	if err := rpc(walletURL, "validate_address", map[string]any{"address": address, "any_net_type": true}, &v); err != nil {
		t.Fatalf("validate_address %s: %v", address, err)
	}
	return v
}

// The library and Monero agree on every address of the shared test vectors:
// the ones a wallet made are valid for their network and kind, and the same
// addresses with one key replaced by a key Monero refuses are not valid at
// all. This is what keeps the library from accepting an address that a
// payout or a block template would later be refused for.
func TestAddressValidationMatchesMonero(t *testing.T) {
	bad, err := addrtest.BadKeys()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range addrtest.ValidAddresses {
		got := askWallet(t, v.Address)
		want := walletVerdict{Valid: true, Integrated: v.Kind == addrtest.Integrated, Subaddress: v.Kind == addrtest.Subaddress, Nettype: v.Network}
		if got != want {
			t.Errorf("%s %s: wallet says %+v, want %+v", v.Network, v.Kind, got, want)
		}
		if accepted, err := libraryNetwork(v.Address, v.Network); accepted != v.Network || err != nil {
			t.Errorf("%s %s: library accepts it for %q with error %v", v.Network, v.Kind, accepted, err)
		}

		spend, view, err := addrtest.Keys(v.Address)
		if err != nil {
			t.Fatal(err)
		}
		var paymentID []byte
		if v.Kind == addrtest.Integrated {
			paymentID = addrtest.PaymentID
		}
		for _, b := range bad {
			for which, keys := range map[string][2][]byte{"spend": {b.Key, view}, "view": {spend, b.Key}} {
				address, err := addrtest.Encode(v.Prefix, keys[0], keys[1], paymentID)
				if err != nil {
					t.Fatal(err)
				}
				what := fmt.Sprintf("%s %s whose %s key is %s", v.Network, v.Kind, which, b.Name)
				if got := askWallet(t, address); got.Valid {
					t.Errorf("%s: wallet says %+v, want not valid", what, got)
				}
				if accepted, err := libraryNetwork(address, v.Network); accepted != "" || !errors.Is(err, support.ErrInvalidAddressKey) {
					t.Errorf("%s: library accepts it for %q, error %v, want ErrInvalidAddressKey", what, accepted, err)
				}
			}
		}
	}

	// The stack's own wallet address, which every block here is mined to.
	if got := askWallet(t, address); !got.Valid {
		t.Errorf("the test wallet's address %s: wallet says %+v", address, got)
	}
	if ok, err := support.IsValidMainnet(address); !ok || err != nil {
		t.Errorf("the test wallet's address %s: IsValidMainnet = %v, %v", address, ok, err)
	}
}

// monerod refuses a block template for an address with a key the library
// refuses, and gives one for the address it came from. monero-wallet-rpc
// refuses a whole transfer when one destination is such an address, which is
// how one bad address would hold up a batch of payouts.
func TestBlockTemplateAndTransferAddressKeys(t *testing.T) {
	ctx := context.Background()
	bad, err := addrtest.BadKeys()
	if err != nil {
		t.Fatal(err)
	}
	// Regtest uses the mainnet prefixes.
	if ok, err := support.IsValidMainnet(address); !ok || err != nil {
		t.Fatalf("the test wallet's address %s: IsValidMainnet = %v, %v", address, ok, err)
	}
	if _, err := d.GetBlockTemplate(ctx, address, 60); err != nil {
		t.Fatalf("template for the test wallet's address: %v", err)
	}
	spend, view, err := addrtest.Keys(address)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		for which, keys := range map[string][2][]byte{"spend": {b.Key, view}, "view": {spend, b.Key}} {
			crafted, err := addrtest.Encode(support.MainnetStandardPrefix, keys[0], keys[1], nil)
			if err != nil {
				t.Fatal(err)
			}
			what := fmt.Sprintf("address whose %s key is %s", which, b.Name)
			if ok, err := support.IsValidMainnet(crafted); ok || !errors.Is(err, support.ErrInvalidAddressKey) {
				t.Errorf("%s: IsValidMainnet = %v, %v, want false, ErrInvalidAddressKey", what, ok, err)
			}
			var daemonErr *daemon.RPCError
			if _, err := d.GetBlockTemplate(ctx, crafted, 60); !errors.As(err, &daemonErr) {
				t.Errorf("%s: get_block_template err = %v, want *RPCError", what, err)
			}

			batch := transferTo(coin / 100)
			batch.Destinations = append(batch.Destinations, wallet.XMRPayment{Amount: coin / 100, Address: crafted})
			var walletErr *wallet.RPCError
			_, err = w.SendXMR(ctx, batch)
			if !errors.As(err, &walletErr) || walletErr.Code != wrongAddress || errors.Is(err, wallet.ErrAmbiguousBroadcast) {
				t.Errorf("%s: transfer err = %v, want the definitive JSON-RPC error %d", what, err, wrongAddress)
			}
		}
	}
}

// wrongAddress is monero-wallet-rpc's WALLET_RPC_ERROR_CODE_WRONG_ADDRESS.
const wrongAddress = -2
