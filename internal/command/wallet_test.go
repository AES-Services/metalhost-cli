package command

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1/iamv1connect"
	walletv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1/walletv1connect"
)

// walletAPI is a fake API for the organizations in orgs. Each has the billing account and the wallet
// that are named after it, unless it is in noBilling.
type walletAPI struct {
	walletv1connect.UnimplementedWalletServiceHandler
	iamv1connect.UnimplementedIamServiceHandler

	orgs, noBilling []string
	everyAccount    bool // the caller may list the accounts of all customers
	auto            *walletv1.AutoRechargeConfig
	rows            int   // of usage and of rates
	fail            error // answers a change

	configured *walletv1.ConfigureAutoRechargeRequest
	alerts     *walletv1.ConfigureWalletAlertsRequest
	charges    []*walletv1.CreateStripeTopUpIntentRequest
	detached   string
	account    string // asked for last
	usage      *walletv1.QueryUsageRequest
	exported   *walletv1.ExportUsageRequest
}

func (a *walletAPI) knows(slug string) bool {
	return slices.Contains(a.orgs, slug) && !slices.Contains(a.noBilling, slug)
}

func (a *walletAPI) wallet(name string) error {
	slug, ok := strings.CutPrefix(name, "wallets/")
	if slug, ok2 := strings.CutSuffix(slug, "-usd"); ok && ok2 && a.knows(slug) {
		return nil
	}
	return connect.NewError(connect.CodeNotFound, errors.New("not found"))
}

func (a *walletAPI) billing(name string) error {
	a.account = name
	if slug, ok := strings.CutPrefix(name, "billing-accounts/"); ok && a.knows(slug) {
		return nil
	}
	return connect.NewError(connect.CodeNotFound, errors.New("The resource could not be found."))
}

func (a *walletAPI) ListMyOrganizations(context.Context, *connect.Request[iamv1.ListMyOrganizationsRequest]) (*connect.Response[iamv1.ListMyOrganizationsResponse], error) {
	resp := &iamv1.ListMyOrganizationsResponse{}
	for _, slug := range a.orgs {
		resp.Organizations = append(resp.Organizations, &iamv1.OrgMembership{OrganizationName: "organizations/" + slug})
	}
	return connect.NewResponse(resp), nil
}

func (a *walletAPI) ListBillingAccounts(context.Context, *connect.Request[walletv1.ListBillingAccountsRequest]) (*connect.Response[walletv1.ListBillingAccountsResponse], error) {
	if !a.everyAccount {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("not allowed"))
	}
	return connect.NewResponse(&walletv1.ListBillingAccountsResponse{BillingAccounts: []*walletv1.BillingAccount{{Name: "billing-accounts/somebody"}}}), nil
}

func (a *walletAPI) GetBillingAccount(_ context.Context, r *connect.Request[walletv1.GetBillingAccountRequest]) (*connect.Response[walletv1.GetBillingAccountResponse], error) {
	return connect.NewResponse(&walletv1.GetBillingAccountResponse{BillingAccount: &walletv1.BillingAccount{Name: r.Msg.GetName()}}), a.billing(r.Msg.GetName())
}

func (a *walletAPI) GetWallet(_ context.Context, r *connect.Request[walletv1.GetWalletRequest]) (*connect.Response[walletv1.GetWalletResponse], error) {
	return connect.NewResponse(&walletv1.GetWalletResponse{Wallet: &walletv1.Wallet{Name: r.Msg.GetName()}}), a.wallet(r.Msg.GetName())
}

func (a *walletAPI) GetWalletBalance(_ context.Context, r *connect.Request[walletv1.GetWalletBalanceRequest]) (*connect.Response[walletv1.GetWalletBalanceResponse], error) {
	return connect.NewResponse(&walletv1.GetWalletBalanceResponse{WalletName: r.Msg.GetName(), BalanceMinor: 1234, Currency: "USD"}), a.wallet(r.Msg.GetName())
}

func (a *walletAPI) ListPaymentMethods(_ context.Context, r *connect.Request[walletv1.ListPaymentMethodsRequest]) (*connect.Response[walletv1.ListPaymentMethodsResponse], error) {
	return connect.NewResponse(&walletv1.ListPaymentMethodsResponse{}), a.billing(r.Msg.GetBillingAccountName())
}

func (a *walletAPI) ListInvoices(_ context.Context, r *connect.Request[walletv1.ListInvoicesRequest]) (*connect.Response[walletv1.ListInvoicesResponse], error) {
	return connect.NewResponse(&walletv1.ListInvoicesResponse{}), a.billing(r.Msg.GetBillingAccountName())
}

func (a *walletAPI) GetCostForecast(_ context.Context, r *connect.Request[walletv1.GetCostForecastRequest]) (*connect.Response[walletv1.GetCostForecastResponse], error) {
	return connect.NewResponse(&walletv1.GetCostForecastResponse{}), a.billing(r.Msg.GetBillingAccountName())
}

func (a *walletAPI) DetachPaymentMethod(_ context.Context, r *connect.Request[walletv1.DetachPaymentMethodRequest]) (*connect.Response[walletv1.DetachPaymentMethodResponse], error) {
	a.detached = r.Msg.GetName()
	return connect.NewResponse(&walletv1.DetachPaymentMethodResponse{}), nil
}

func (a *walletAPI) GetAutoRechargeConfig(_ context.Context, r *connect.Request[walletv1.GetAutoRechargeConfigRequest]) (*connect.Response[walletv1.GetAutoRechargeConfigResponse], error) {
	return connect.NewResponse(&walletv1.GetAutoRechargeConfigResponse{Config: a.auto}), a.wallet(r.Msg.GetWalletName())
}

func (a *walletAPI) ConfigureAutoRecharge(_ context.Context, r *connect.Request[walletv1.ConfigureAutoRechargeRequest]) (*connect.Response[walletv1.ConfigureAutoRechargeResponse], error) {
	a.configured = r.Msg
	return connect.NewResponse(&walletv1.ConfigureAutoRechargeResponse{}), nil
}

func (a *walletAPI) ConfigureWalletAlerts(_ context.Context, r *connect.Request[walletv1.ConfigureWalletAlertsRequest]) (*connect.Response[walletv1.ConfigureWalletAlertsResponse], error) {
	a.alerts = r.Msg
	return connect.NewResponse(&walletv1.ConfigureWalletAlertsResponse{}), nil
}

func (a *walletAPI) CreateStripeTopUpIntent(_ context.Context, r *connect.Request[walletv1.CreateStripeTopUpIntentRequest]) (*connect.Response[walletv1.CreateStripeTopUpIntentResponse], error) {
	a.charges = append(a.charges, r.Msg)
	return connect.NewResponse(&walletv1.CreateStripeTopUpIntentResponse{TopUp: &walletv1.TopUp{Name: "topUps/one"}}), a.fail
}

// page is the part of n rows that a request asks for, and the token of the next one.
func page(n int, size int32, token string) (from, to int, next string) {
	from, _ = strconv.Atoi(token)
	if to = from + int(size); to < n {
		return from, to, strconv.Itoa(to)
	}
	return from, n, ""
}

func (a *walletAPI) ListPublicMeterRates(_ context.Context, r *connect.Request[walletv1.ListPublicMeterRatesRequest]) (*connect.Response[walletv1.ListPublicMeterRatesResponse], error) {
	from, to, next := page(a.rows, r.Msg.GetPageSize(), r.Msg.GetPageToken())
	resp := &walletv1.ListPublicMeterRatesResponse{NextPageToken: next}
	for i := from; i < to; i++ {
		resp.PublicMeterRates = append(resp.PublicMeterRates, &walletv1.PublicMeterRate{Meter: "meter-" + strconv.Itoa(i) + "."})
	}
	return connect.NewResponse(resp), nil
}

func (a *walletAPI) QueryUsage(_ context.Context, r *connect.Request[walletv1.QueryUsageRequest]) (*connect.Response[walletv1.QueryUsageResponse], error) {
	a.usage = r.Msg
	from, to, next := page(a.rows, r.Msg.GetPageSize(), r.Msg.GetPageToken())
	resp := &walletv1.QueryUsageResponse{NextPageToken: next}
	for i := from; i < to; i++ {
		resp.Rows = append(resp.Rows, &walletv1.UsageRow{Meter: "meter-" + strconv.Itoa(i) + "."})
	}
	return connect.NewResponse(resp), nil
}

func (a *walletAPI) ExportUsage(_ context.Context, r *connect.Request[walletv1.ExportUsageRequest]) (*connect.Response[walletv1.ExportUsageResponse], error) {
	a.exported = r.Msg
	return connect.NewResponse(&walletv1.ExportUsageResponse{}), nil
}

// runWallet runs one wallet command against the fake API. answer is what a person at the terminal
// types; without a terminal nobody is asked.
func runWallet(t *testing.T, api *walletAPI, terminal bool, answer string, args ...string) cliResult {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_FORMAT", "METALHOST_REGION"} {
		t.Setenv(key, "")
	}
	saved := stdinIsTerminal
	stdinIsTerminal = func(*cobra.Command) bool { return terminal }
	defer func() { stdinIsTerminal = saved }()
	mux := http.NewServeMux()
	mux.Handle(walletv1connect.NewWalletServiceHandler(api))
	mux.Handle(iamv1connect.NewIamServiceHandler(api))
	server := restServer(mux)
	defer server.Close()
	return runCLI(t, answer, append([]string{"--endpoint", server.URL, "wallet"}, args...)...)
}

// noScope clears the organization and the project that the environment sets.
func noScope(t *testing.T) {
	t.Setenv("METALHOST_ORGANIZATION", "")
	t.Setenv("METALHOST_PROJECT", "")
}

func TestAutoRechargeKeepsWhatIsNotNamed(t *testing.T) {
	noScope(t)
	api := &walletAPI{orgs: []string{"acme"}, auto: &walletv1.AutoRechargeConfig{Enabled: true, ThresholdMinor: 1000, AmountMinor: 5000, PaymentMethodName: "payment-methods/one", Currency: "USD"}}
	got := runWallet(t, api, false, "", "auto-recharge", "configure", "wallets/acme-usd", "--amount-minor", "10000")
	if got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	if c := api.configured; !c.GetEnabled() || c.GetThresholdMinor() != 1000 || c.GetAmountMinor() != 10000 || c.GetPaymentMethodName() != "payment-methods/one" {
		t.Fatalf("sent %v", c)
	}
	requireText(t, "stderr", got.stderr, "Whenever the balance of wallets/acme-usd is below $10.00, $100.00 will be charged to payment-methods/one.")
}

func TestAutoRechargeOff(t *testing.T) {
	noScope(t)
	api := &walletAPI{orgs: []string{"acme"}}
	if got := runWallet(t, api, false, "", "auto-recharge", "configure", "wallets/acme-usd", "--enabled=false"); got.code != 0 || api.configured == nil || api.configured.GetEnabled() {
		t.Fatalf("code %d, sent %v:\n%s", got.code, api.configured, got.stderr)
	}
}

func TestAutoRechargeRefuses(t *testing.T) {
	noScope(t)
	off := &walletv1.AutoRechargeConfig{ThresholdMinor: 1000, AmountMinor: 5000, Currency: "USD"}
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"no flag", "nothing to change", nil},
		{"settings while it is off", "Add --enabled", []string{"--amount-minor", "10000"}},
		{"off with settings", "Leave out the other flags", []string{"--enabled=false", "--amount-minor", "10000"}},
		{"on without a card", "also needs --payment-method", []string{"--enabled"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &walletAPI{orgs: []string{"acme"}, auto: off}
			got := runWallet(t, api, false, "", append([]string{"auto-recharge", "configure", "wallets/acme-usd"}, tc.args...)...)
			if got.code != exitInvalid || api.configured != nil {
				t.Fatalf("code %d, sent %v:\n%s", got.code, api.configured, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
		})
	}
}

func TestAutoRechargeAsksAtTheTerminal(t *testing.T) {
	noScope(t)
	api := &walletAPI{orgs: []string{"acme"}, auto: &walletv1.AutoRechargeConfig{Enabled: true, ThresholdMinor: 1000, AmountMinor: 5000, PaymentMethodName: "payment-methods/one"}}
	args := []string{"auto-recharge", "configure", "wallets/acme-usd", "--amount-minor", "10000"}
	if got := runWallet(t, api, true, "n\n", args...); got.code == 0 || api.configured != nil {
		t.Fatalf("no: code %d, sent %v:\n%s", got.code, api.configured, got.stderr)
	}
	if got := runWallet(t, api, true, "", append(args, "--yes")...); got.code != 0 || api.configured == nil {
		t.Fatalf("--yes: code %d, sent %v:\n%s", got.code, api.configured, got.stderr)
	}
}

func TestWalletAlertsChangeOnlyWhatIsNamed(t *testing.T) {
	noScope(t)
	number := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name          string
		args          []string
		balance, days *int64 // nil is left out of the request, which keeps the alert; 0 clears it
	}{
		{"set one", []string{"--days-remaining-alert", "5"}, nil, number(5)},
		{"clear the balance alert", []string{"--clear-balance-alert"}, number(0), nil},
		{"clear the days alert", []string{"--clear-days-alert"}, nil, number(0)},
		{"set one and clear the other", []string{"--balance-alert-minor", "2000", "--clear-days-alert"}, number(2000), number(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &walletAPI{orgs: []string{"acme"}}
			got := runWallet(t, api, false, "", append([]string{"alerts", "configure", "wallets/acme-usd"}, tc.args...)...)
			if got.code != 0 {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
			if b := api.alerts.BalanceAlertMinor; (b == nil) != (tc.balance == nil) || b != nil && *b != *tc.balance {
				t.Errorf("balance alert %v", b)
			}
			if d := api.alerts.DaysRemainingAlert; (d == nil) != (tc.days == nil) || d != nil && int64(*d) != *tc.days {
				t.Errorf("days alert %v", d)
			}
		})
	}
	for _, args := range [][]string{nil, {"--balance-alert-minor", "2000", "--clear-balance-alert"}} {
		api := &walletAPI{orgs: []string{"acme"}}
		if got := runWallet(t, api, false, "", append([]string{"alerts", "configure", "wallets/acme-usd"}, args...)...); got.code != exitInvalid || api.alerts != nil {
			t.Errorf("%v: code %d, sent %v", args, got.code, api.alerts)
		}
	}
}

func TestDetachPaymentMethodAsksAtTheTerminal(t *testing.T) {
	noScope(t)
	api := &walletAPI{}
	if got := runWallet(t, api, true, "n\n", "payment-method", "detach", "payment-methods/one"); got.code == 0 || api.detached != "" {
		t.Fatalf("no: code %d, removed %q:\n%s", got.code, api.detached, got.stderr)
	}
	got := runWallet(t, api, false, "", "payment-method", "detach", "payment-methods/one")
	if got.code != 0 || api.detached != "payment-methods/one" {
		t.Fatalf("a script: code %d, removed %q:\n%s", got.code, api.detached, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "payment-methods/one", "Automatic top-up stops working")
}

func TestBillingCommandsUseTheAccountOfTheOrganization(t *testing.T) {
	for _, tc := range []struct {
		name, active string
		orgs         []string
		want         string // "" is refused
		stderr       string
	}{
		{"one organization", "", []string{"acme"}, "acme", ""},
		{"the active one", "organizations/other", []string{"acme", "other"}, "other", ""},
		{"the active one by its short name", "other", []string{"acme", "other"}, "other", ""},
		{"several", "", []string{"acme", "other"}, "", "--org:\n  - organizations/acme\n  - organizations/other"},
		{"none", "", nil, "", "not a member of any organization"},
	} {
		for _, command := range []string{"payment-method list", "invoice list", "forecast", "get", "balance"} {
			t.Run(tc.name+", "+command, func(t *testing.T) {
				noScope(t)
				t.Setenv("METALHOST_ORGANIZATION", tc.active)
				api := &walletAPI{orgs: tc.orgs}
				got := runWallet(t, api, false, "", strings.Fields(command)...)
				if tc.want == "" {
					if got.code != exitInvalid || api.account != "" {
						t.Fatalf("code %d, asked for %q:\n%s", got.code, api.account, got.stderr)
					}
					requireText(t, "stderr", got.stderr, tc.stderr)
					return
				}
				if got.code != 0 {
					t.Fatalf("code %d:\n%s", got.code, got.stderr)
				}
				if command == "get" || command == "balance" {
					requireText(t, "stdout", got.stdout, "wallets/"+tc.want+"-usd")
				} else if api.account != "billing-accounts/"+tc.want {
					t.Fatalf("asked for %q", api.account)
				}
			})
		}
	}
}

func TestNameOfAnOrganizationIsNoWallet(t *testing.T) {
	noScope(t)
	for _, tc := range []struct{ args, want string }{
		{"balance acme", "Did you mean wallets/acme-usd?"},
		{"get wallets/acme", "Did you mean wallets/acme-usd?"},
		{"auto-recharge get acme", "Did you mean wallets/acme-usd?"},
		{"auto-recharge configure acme --enabled", "Did you mean wallets/acme-usd?"},
		{"forecast --billing-account organizations/acme", "Did you mean billing-accounts/acme?"},
		{"balance wallets/other-usd", "wallets/other-usd was not found, or your role"},
	} {
		got := runWallet(t, &walletAPI{orgs: []string{"acme"}}, false, "", strings.Fields(tc.args)...)
		if got.code != exitNotFound || !strings.Contains(got.stderr, tc.want) {
			t.Errorf("%s: code %d:\n%s", tc.args, got.code, got.stderr)
		}
	}
}

// A table shows the ID of an invoice, and the API wants its account too.
func TestInvoiceByItsID(t *testing.T) {
	const whole = "billing-accounts/acme/invoices/7"
	for _, typed := range []string{"7", whole} {
		api := newFakeAPI(t, map[string][]string{"GetInvoice": {`{}`}, "DownloadInvoicePDF": {`{}`}})
		for method, command := range map[string]string{"GetInvoice": "get", "DownloadInvoicePDF": "pdf"} {
			if got := api.run(t, "--org", "acme", "wallet", "invoice", command, typed); got.code != 0 {
				t.Fatal(got.stderr)
			}
			requireText(t, method, api.only(t, method).body, `"`+whole+`"`)
		}
	}
}

func TestShortNameOfABillingAccount(t *testing.T) {
	noScope(t)
	for _, args := range []string{"account get acme", "forecast --billing-account acme"} {
		if got := runWallet(t, &walletAPI{orgs: []string{"acme"}}, false, "", strings.Fields(args)...); got.code != 0 {
			t.Errorf("%s: code %d:\n%s", args, got.code, got.stderr)
		}
	}
}

func TestAccountListOfACustomer(t *testing.T) {
	noScope(t)
	api := &walletAPI{orgs: []string{"acme", "other", "third"}, noBilling: []string{"third"}}
	got := runWallet(t, api, false, "", "account", "list", "-q")
	if got.code != 0 || got.stdout != "billing-accounts/acme\nbilling-accounts/other\n" {
		t.Fatalf("code %d, stdout %q:\n%s", got.code, got.stdout, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "does not include billing", "organizations/third")

	if got := runWallet(t, api, false, "", "account", "list", "-q", "--org", "organizations/other"); got.stdout != "billing-accounts/other\n" {
		t.Fatalf("--org: code %d, stdout %q:\n%s", got.code, got.stdout, got.stderr)
	}
	api.everyAccount = true
	if got := runWallet(t, api, false, "", "account", "list", "-q"); got.stdout != "billing-accounts/somebody\n" {
		t.Fatalf("every account: code %d, stdout %q:\n%s", got.code, got.stdout, got.stderr)
	}
}

func TestUsageScope(t *testing.T) {
	for _, tc := range []struct {
		name, project, org string // from the profile
		args               []string
		want               [2]string // project, organization
	}{
		{"the active project, not all of its organization", "projects/a", "organizations/acme", nil, [2]string{"organizations/acme/projects/a", ""}},
		{"no active project", "", "organizations/acme", nil, [2]string{"", "organizations/acme"}},
		{"another project", "projects/a", "organizations/acme", []string{"--project", "projects/b"}, [2]string{"organizations/acme/projects/b", ""}},
		{"an organization", "projects/a", "", []string{"--org", "organizations/acme"}, [2]string{"", "organizations/acme"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("METALHOST_PROJECT", tc.project)
			t.Setenv("METALHOST_ORGANIZATION", tc.org)
			api := &walletAPI{}
			runWallet(t, api, false, "", append([]string{"usage", "query"}, tc.args...)...)
			if got := [2]string{api.usage.GetProjectName(), api.usage.GetOrganizationName()}; got != tc.want {
				t.Errorf("query: %q", got)
			}
			runWallet(t, api, false, "", append([]string{"usage", "export"}, tc.args...)...)
			if got := [2]string{api.exported.GetProjectName(), api.exported.GetOrganizationName()}; got != tc.want {
				t.Errorf("export: %q", got)
			}
		})
	}
	noScope(t)
	api := &walletAPI{}
	if got := runWallet(t, api, false, "", "usage", "query"); got.code != exitInvalid || api.usage != nil {
		t.Errorf("no scope: code %d, sent %v", got.code, api.usage)
	}
}

func TestRatesAndUsageHavePages(t *testing.T) {
	noScope(t)
	t.Setenv("METALHOST_PROJECT", "projects/a")
	for _, tc := range []struct {
		args string
		rows int // how many are shown of 120
	}{
		{"rates", 100},
		{"rates --all", 120},
		{"rates --page-token 100", 20},
		{"usage query", 50},
		{"usage query --all", 120},
		{"usage query --page-token 100", 20},
	} {
		got := runWallet(t, &walletAPI{rows: 120}, false, "", append(strings.Fields(tc.args), "-o", "json")...)
		if n := strings.Count(got.stdout, `"meter-`); got.code != 0 || n != tc.rows {
			t.Errorf("%s: code %d, %d rows, want %d:\n%s", tc.args, got.code, n, tc.rows, got.stderr)
		}
	}
}
