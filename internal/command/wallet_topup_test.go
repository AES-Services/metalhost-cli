package command

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
)

var savedCardTopUp = []string{"topup", "stripe", "--wallet", "wallets/acme-usd", "--amount-minor", "2500", "--payment-method", "payment-methods/one"}

// A saved card is charged at once, so its request always has a key, and the user knows it before the
// answer: only with it is a repeat no second charge.
func TestTopUpOfASavedCardHasAKey(t *testing.T) {
	noScope(t)
	api := &walletAPI{fail: connect.NewError(connect.CodeInternal, errors.New("your card may have been charged"))}
	got := runWallet(t, api, false, "", savedCardTopUp...)
	if len(api.charges) != 1 || !uuidKey.MatchString(api.charges[0].GetIdempotencyKey()) {
		t.Fatalf("sent %v:\n%s", api.charges, got.stderr)
	}
	key := api.charges[0].GetIdempotencyKey()
	if got.code != exitUnavailable {
		t.Errorf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "Charging $25.00 to the saved card payment-methods/one, for wallets/acme-usd.", "Idempotency key "+key,
		"we do not know whether the card was charged (your card may have been charged)", "again with --idempotency-key "+key)

	api.fail = nil
	if got := runWallet(t, api, false, "", append(savedCardTopUp, "--idempotency-key", key)...); got.code != 0 || api.charges[1].GetIdempotencyKey() != key {
		t.Fatalf("again: code %d, sent %v:\n%s", got.code, api.charges[1], got.stderr)
	}
}

func TestTopUpAsksAtTheTerminal(t *testing.T) {
	noScope(t)
	api := &walletAPI{}
	got := runWallet(t, api, true, "n\n", savedCardTopUp...)
	if got.code == 0 || len(api.charges) != 0 {
		t.Fatalf("no: code %d, sent %v:\n%s", got.code, api.charges, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "Charge $25.00? [y/N]")
	if got := runWallet(t, api, true, "y\n", savedCardTopUp...); got.code != 0 || len(api.charges) != 1 {
		t.Fatalf("yes: code %d, sent %v:\n%s", got.code, api.charges, got.stderr)
	}
	if got := runWallet(t, api, true, "", append(savedCardTopUp, "--yes")...); got.code != 0 || len(api.charges) != 2 {
		t.Fatalf("--yes: code %d, sent %v:\n%s", got.code, api.charges, got.stderr)
	}
}

func TestTopUpRefusedBeforeAnythingIsSent(t *testing.T) {
	noScope(t)
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"no card", "open Billing in the web app", []string{"--wallet", "wallets/acme-usd", "--amount-minor", "2500"}},
		{"no wallet", "--wallet", []string{"--amount-minor", "2500", "--payment-method", "payment-methods/one"}},
		{"no amount", "5000 is $50.00", []string{"--wallet", "wallets/acme-usd", "--payment-method", "payment-methods/one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &walletAPI{}
			got := runWallet(t, api, false, "", append([]string{"topup", "stripe"}, tc.args...)...)
			if got.code != exitInvalid || len(api.charges) != 0 {
				t.Fatalf("code %d, sent %v:\n%s", got.code, api.charges, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "nothing was charged", tc.want)
		})
	}
	got := runCLI(t, "", "--endpoint", "https://api.metalhost.invalid", "wallet", "topup", "stripe")
	requireText(t, "stderr", got.stderr, "https://app.metalhost.invalid")
}
