package command

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
	invoicingv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1"
)

// prepaidServer is a server without a contract, paid for three months at a time until a day that has
// not come yet.
func prepaidServer() *salesAPI {
	return &salesAPI{instance: &baremetalv1.BareMetalInstance{Name: "bare-metal-instances/web-1", BillingMode: computev1.BillingMode_BILLING_MODE_MONTHLY_3,
		MonthlyPriceMinor: 50000, Currency: "USD", CommitmentEndAtUnix: time.Date(2999, 1, 31, 12, 0, 0, 0, time.UTC).Unix(), PublicIpv4Cidr: "203.0.113.8/32"}}
}

func TestRenewAsksAtATerminal(t *testing.T) {
	api := prepaidServer()
	got := runSales(t, api, true, "n\n", "renew", "web-1")
	if got.code != 1 || len(api.renewalKeys) != 0 {
		t.Fatalf("declined: code %d, renewed %d times", got.code, len(api.renewalKeys))
	}
	requireText(t, "stderr", got.stderr, "web-1 is renewed for 3 months, from the end of its current term on 2999-01-31",
		"about $1500.00 at $500.00 a month, before any discount for the term and without its public IPv4 addresses", "Renew web-1 for 3 months and pay about $1500.00 now?")
	if got = runSales(t, api, true, "y\n", "renew", "web-1"); got.code != 0 || len(api.renewalKeys) != 1 {
		t.Fatalf("code %d, renewed %d times:\n%s", got.code, len(api.renewalKeys), got.stderr)
	}
	requireText(t, "stdout", got.stdout, "$1425.00")
	if got = runSales(t, api, true, "", "renew", "web-1", "--yes"); got.code != 0 || len(api.renewalKeys) != 2 || strings.Contains(got.stderr, "[y/N]") {
		t.Fatalf("with --yes: code %d, renewed %d times:\n%s", got.code, len(api.renewalKeys), got.stderr)
	}
}

// Scripts ran the command before it had a question.
func TestRenewInAScriptGoesOnAndSaysWhatItCosts(t *testing.T) {
	api := prepaidServer()
	got := runSales(t, api, false, "", "renew", "web-1")
	if got.code != 0 || len(api.renewalKeys) != 1 {
		t.Fatalf("code %d, renewed %d times:\n%s", got.code, len(api.renewalKeys), got.stderr)
	}
	requireText(t, "stderr", got.stderr, "about $1500.00")
	if strings.Contains(got.stdout, "about") {
		t.Fatalf("stdout:\n%s", got.stdout)
	}
}

// Another request without the key of the first would buy another term.
func TestRenewWithoutAnAnswerNamesTheKey(t *testing.T) {
	api := prepaidServer()
	api.renewErr = connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	got := runSales(t, api, false, "", "renew", "web-1")
	if got.code != 6 || len(api.renewalKeys) != 1 || api.renewalKeys[0] == "" {
		t.Fatalf("code %d, keys %q", got.code, api.renewalKeys)
	}
	key := api.renewalKeys[0]
	requireText(t, "stderr", got.stderr, "we do not know whether web-1 was renewed", "Run the same command again with --idempotency-key "+key)

	api.renewErr = nil
	got = runSales(t, api, false, "", "renew", "web-1", "--idempotency-key", key)
	if got.code != 0 || !slices.Equal(api.renewalKeys, []string{key, key}) {
		t.Fatalf("code %d, keys %q", got.code, api.renewalKeys)
	}
	requireText(t, "stderr", got.stderr, "nothing more is paid")
}

func TestRenewOfAServerWithoutAPrepaidTerm(t *testing.T) {
	for mode, want := range map[computev1.BillingMode]string{
		computev1.BillingMode_BILLING_MODE_HOURLY:    "web-1 is billed by the hour",
		computev1.BillingMode_BILLING_MODE_COMMITTED: "`metalhost baremetal contract get web-1`",
	} {
		api := prepaidServer()
		api.instance.BillingMode = mode
		got := runSales(t, api, true, "y\n", "renew", "web-1")
		if got.code != 2 || len(api.renewalKeys) != 0 || strings.Contains(got.stderr, "[y/N]") {
			t.Fatalf("%s: code %d, renewed %d times:\n%s", mode, got.code, len(api.renewalKeys), got.stderr)
		}
		requireText(t, "stderr", got.stderr, "nothing was renewed", want)
	}
}

// A term that has run out is followed by one that starts now, and what is not known is not made up.
func TestRenewSaysOnlyWhatItKnows(t *testing.T) {
	api := prepaidServer()
	api.instance.CommitmentEndAtUnix, api.instance.PublicIpv4Cidr = time.Now().Add(-time.Hour).Unix(), ""
	got := runSales(t, api, true, "n\n", "renew", "web-1")
	requireText(t, "stderr", got.stderr, "for 3 months, from now.", "before any discount for the term.")
	api.instance.MonthlyPriceMinor = 0
	got = runSales(t, api, true, "n\n", "renew", "web-1")
	requireText(t, "stderr", got.stderr, "Renew web-1 and pay for the whole term now?")
	if strings.Contains(got.stderr, "$") {
		t.Fatalf("a price that is not known:\n%s", got.stderr)
	}
}

func TestRestartsAskAtATerminal(t *testing.T) {
	for _, tc := range []struct {
		args []string
		from string
		sent string
	}{
		{[]string{"rescue", "enter", "web-1", "--rescue-image-url", "https://example.com/r.iso"}, "into the rescue system", "rescue bare-metal-instances/web-1 https://example.com/r.iso"},
		{[]string{"rescue", "exit", "web-1"}, "from its own disk", "disk bare-metal-instances/web-1"},
		{[]string{"boot-device", "web-1", "--device", "cdrom"}, "from the attached ISO", "CDROM bare-metal-instances/web-1"},
		{[]string{"boot-device", "web-1", "--device", "pxe"}, "from the network", "PXE bare-metal-instances/web-1"},
	} {
		t.Run(strings.Join(tc.args[:2], " "), func(t *testing.T) {
			api := &salesAPI{}
			got := runSales(t, api, true, "n\n", tc.args...)
			if got.code != 1 || len(api.restarted) != 0 {
				t.Fatalf("declined: code %d, sent %q", got.code, api.restarted)
			}
			requireText(t, "stderr", got.stderr, "web-1 is restarted at once, "+tc.from, "Restart web-1 now?")
			// Scripts ran these commands before they had a question.
			if got = runSales(t, api, false, "", tc.args...); got.code != 0 || !slices.Equal(api.restarted, []string{tc.sent}) {
				t.Fatalf("in a script: code %d, sent %q:\n%s", got.code, api.restarted, got.stderr)
			}
			if got = runSales(t, api, true, "", append(tc.args, "--yes")...); got.code != 0 || len(api.restarted) != 2 {
				t.Fatalf("with --yes: code %d, sent %q:\n%s", got.code, api.restarted, got.stderr)
			}
		})
	}
}

// The secret is for the payment form of the web app. Output ends up in logs.
func TestInvoiceKeepsThePaymentSecret(t *testing.T) {
	for _, format := range []string{"table", "json", "yaml"} {
		api := &salesAPI{invoice: &invoicingv1.Invoice{Name: "invoices/i-1", ActivePayment: &invoicingv1.InvoiceCollectionPayment{
			Name: "payment-1", ClientSecret: "pi_1_secret_x", StripePaymentMethodId: "pm_1"}}}
		got := runSales(t, api, false, "", "invoices", "get", "i-1", "-o", format)
		requireText(t, "stdout", got.stdout, "invoices/i-1", "payment-1")
		if out := got.stdout + got.stderr; got.code != 0 || strings.Contains(out, "pi_1_secret_x") || strings.Contains(out, "pm_1") {
			t.Fatalf("%s: code %d:\n%s", format, got.code, out)
		}
		requireText(t, "stderr", got.stderr, "waits for you to approve it with your bank")
	}
	api := &salesAPI{invoice: &invoicingv1.Invoice{Name: "invoices/i-1"}}
	if got := runSales(t, api, false, "", "invoices", "get", "i-1"); got.code != 0 || got.stderr != "" {
		t.Fatalf("no payment: code %d:\n%s", got.code, got.stderr)
	}
}
