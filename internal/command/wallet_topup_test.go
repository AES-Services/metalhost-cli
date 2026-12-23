package command

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	walletv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/wallet/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/wallet/v1/walletv1connect"
)

type topUpAPI struct {
	walletv1connect.UnimplementedWalletServiceHandler
	keys []string
	fail error
}

func (a *topUpAPI) CreateStripeTopUpIntent(_ context.Context, r *connect.Request[walletv1.CreateStripeTopUpIntentRequest]) (*connect.Response[walletv1.CreateStripeTopUpIntentResponse], error) {
	a.keys = append(a.keys, r.Msg.GetIdempotencyKey())
	if a.fail != nil {
		return nil, a.fail
	}
	return connect.NewResponse(&walletv1.CreateStripeTopUpIntentResponse{}), nil
}

// A saved card is charged at once, so its request always has a key, and the user knows it before the
// answer: only with it is a repeat no second charge.
func TestTopUpOfASavedCardHasAKey(t *testing.T) {
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_ORGANIZATION", "METALHOST_PROJECT", "METALHOST_REGION", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	api := &topUpAPI{}
	mux := http.NewServeMux()
	mux.Handle(walletv1connect.NewWalletServiceHandler(api))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	run := func(args ...string) cliResult {
		return runCLI(t, "", append([]string{"--endpoint", server.URL, "wallet", "topup", "stripe", "--wallet", "wallets/w", "--amount-minor", "2500"}, args...)...)
	}

	if got := run(); got.code != 0 || api.keys[0] != "" || got.stderr != "" {
		t.Fatalf("a new card: code %d, key %q:\n%s", got.code, api.keys[0], got.stderr)
	}
	api.fail = connect.NewError(connect.CodeInternal, errors.New("we could not confirm this payment"))
	got := run("--payment-method", "payment-methods/one")
	key := api.keys[1]
	if got.code == 0 || !uuidKey.MatchString(key) {
		t.Fatalf("code %d, key %q:\n%s", got.code, key, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "--idempotency-key "+key, "It will not charge the card twice.", "we could not confirm this payment")
	api.fail = nil
	if got := run("--payment-method", "payment-methods/one", "--idempotency-key", key); got.code != 0 || api.keys[2] != key {
		t.Fatalf("again: code %d, key %q:\n%s", got.code, api.keys[2], got.stderr)
	}
}
