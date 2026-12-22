package command

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/baremetal/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/baremetal/v1/baremetalv1connect"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/compute/v1"
	invoicingv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/invoicing/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/invoicing/v1/invoicingv1connect"
)

const (
	testProject = "organizations/acme/projects/main"
	testKey     = "11111111-2222-4333-8444-555555555555"
)

// salesAPI is a fake API: each field answers one method, and every request is recorded.
type salesAPI struct {
	baremetalv1connect.UnimplementedBareMetalServiceHandler
	baremetalv1connect.UnimplementedBareMetalCatalogServiceHandler
	baremetalv1connect.UnimplementedBareMetalOrderServiceHandler
	baremetalv1connect.UnimplementedBareMetalContractServiceHandler
	baremetalv1connect.UnimplementedBareMetalHandoverServiceHandler
	invoicingv1connect.UnimplementedInvoicingServiceHandler

	paths []string

	preview   *baremetalv1.PreviewBareMetalOrderResponse
	previewed *baremetalv1.PreviewBareMetalOrderRequest
	place     func() (*baremetalv1.BareMetalOrder, error)
	placed    []*baremetalv1.PlaceBareMetalOrderRequest
	orders    []*baremetalv1.BareMetalOrder
	listed    []*baremetalv1.ListBareMetalOrdersRequest
	cancelled *baremetalv1.CancelBareMetalOrderRequest

	contract   *baremetalv1.BareMetalCommitment
	asked      *baremetalv1.GetBareMetalCommitmentRequest
	endPreview *baremetalv1.PreviewEndBareMetalServiceResponse
	endErr     error
	ended      []*baremetalv1.EndBareMetalServiceRequest
	kept       *baremetalv1.CancelEndBareMetalServiceRequest

	renewalOff *baremetalv1.SetBareMetalAutorenewRequest
	charged    bool

	handover *baremetalv1.BareMetalHandover
	accepted *baremetalv1.AcceptBareMetalServerRequest

	configurator *baremetalv1.BareMetalConfigurator
	skus         []*baremetalv1.BareMetalSku
	invoices     []*invoicingv1.Invoice
	console      *baremetalv1.GetBareMetalConsoleURLResponse
	instance     *baremetalv1.BareMetalInstance
}

func (a *salesAPI) PreviewBareMetalOrder(_ context.Context, r *connect.Request[baremetalv1.PreviewBareMetalOrderRequest]) (*connect.Response[baremetalv1.PreviewBareMetalOrderResponse], error) {
	a.previewed = r.Msg
	return connect.NewResponse(a.preview), nil
}

func (a *salesAPI) PlaceBareMetalOrder(_ context.Context, r *connect.Request[baremetalv1.PlaceBareMetalOrderRequest]) (*connect.Response[baremetalv1.PlaceBareMetalOrderResponse], error) {
	a.placed = append(a.placed, r.Msg)
	order, err := a.place()
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&baremetalv1.PlaceBareMetalOrderResponse{Order: order}), nil
}

// ListBareMetalOrders serves one order a page, so a caller that reads only the first is caught.
func (a *salesAPI) ListBareMetalOrders(_ context.Context, r *connect.Request[baremetalv1.ListBareMetalOrdersRequest]) (*connect.Response[baremetalv1.ListBareMetalOrdersResponse], error) {
	a.listed = append(a.listed, proto.Clone(r.Msg).(*baremetalv1.ListBareMetalOrdersRequest))
	at := len(r.Msg.GetPageToken())
	resp := &baremetalv1.ListBareMetalOrdersResponse{}
	if at < len(a.orders) {
		resp.Orders = a.orders[at : at+1]
	}
	if at+1 < len(a.orders) {
		resp.NextPageToken = strings.Repeat("x", at+1)
	}
	return connect.NewResponse(resp), nil
}

func (a *salesAPI) GetBareMetalOrder(context.Context, *connect.Request[baremetalv1.GetBareMetalOrderRequest]) (*connect.Response[baremetalv1.GetBareMetalOrderResponse], error) {
	return connect.NewResponse(&baremetalv1.GetBareMetalOrderResponse{Order: a.orders[0]}), nil
}

func (a *salesAPI) CancelBareMetalOrder(_ context.Context, r *connect.Request[baremetalv1.CancelBareMetalOrderRequest]) (*connect.Response[baremetalv1.CancelBareMetalOrderResponse], error) {
	a.cancelled = r.Msg
	return connect.NewResponse(&baremetalv1.CancelBareMetalOrderResponse{Order: a.orders[0]}), nil
}

func (a *salesAPI) GetBareMetalCommitment(_ context.Context, r *connect.Request[baremetalv1.GetBareMetalCommitmentRequest]) (*connect.Response[baremetalv1.GetBareMetalCommitmentResponse], error) {
	a.asked = r.Msg
	return connect.NewResponse(&baremetalv1.GetBareMetalCommitmentResponse{Commitment: a.contract}), nil
}

func (a *salesAPI) PreviewEndBareMetalService(context.Context, *connect.Request[baremetalv1.PreviewEndBareMetalServiceRequest]) (*connect.Response[baremetalv1.PreviewEndBareMetalServiceResponse], error) {
	return connect.NewResponse(a.endPreview), nil
}

func (a *salesAPI) EndBareMetalService(_ context.Context, r *connect.Request[baremetalv1.EndBareMetalServiceRequest]) (*connect.Response[baremetalv1.EndBareMetalServiceResponse], error) {
	a.ended = append(a.ended, r.Msg)
	if a.endErr != nil {
		return nil, a.endErr
	}
	return connect.NewResponse(&baremetalv1.EndBareMetalServiceResponse{Commitment: a.contract}), nil
}

func (a *salesAPI) CancelEndBareMetalService(_ context.Context, r *connect.Request[baremetalv1.CancelEndBareMetalServiceRequest]) (*connect.Response[baremetalv1.CancelEndBareMetalServiceResponse], error) {
	a.kept = r.Msg
	return connect.NewResponse(&baremetalv1.CancelEndBareMetalServiceResponse{Commitment: a.contract}), nil
}

func (a *salesAPI) SetBareMetalAutorenew(_ context.Context, r *connect.Request[baremetalv1.SetBareMetalAutorenewRequest]) (*connect.Response[baremetalv1.SetBareMetalAutorenewResponse], error) {
	a.renewalOff = r.Msg
	return connect.NewResponse(&baremetalv1.SetBareMetalAutorenewResponse{TermEndDate: "2027-01-31", NextTermAlreadyCharged: a.charged}), nil
}

func (a *salesAPI) GetBareMetalHandover(context.Context, *connect.Request[baremetalv1.GetBareMetalHandoverRequest]) (*connect.Response[baremetalv1.GetBareMetalHandoverResponse], error) {
	return connect.NewResponse(&baremetalv1.GetBareMetalHandoverResponse{Handover: a.handover}), nil
}

func (a *salesAPI) AcceptBareMetalServer(_ context.Context, r *connect.Request[baremetalv1.AcceptBareMetalServerRequest]) (*connect.Response[baremetalv1.AcceptBareMetalServerResponse], error) {
	a.accepted = r.Msg
	return connect.NewResponse(&baremetalv1.AcceptBareMetalServerResponse{Handover: a.handover}), nil
}

func (a *salesAPI) ListBareMetalSkus(context.Context, *connect.Request[baremetalv1.ListBareMetalSkusRequest]) (*connect.Response[baremetalv1.ListBareMetalSkusResponse], error) {
	return connect.NewResponse(&baremetalv1.ListBareMetalSkusResponse{Skus: a.skus}), nil
}

func (a *salesAPI) GetBareMetalConfigurator(context.Context, *connect.Request[baremetalv1.GetBareMetalConfiguratorRequest]) (*connect.Response[baremetalv1.GetBareMetalConfiguratorResponse], error) {
	return connect.NewResponse(&baremetalv1.GetBareMetalConfiguratorResponse{Configurator: a.configurator}), nil
}

func (a *salesAPI) ListInvoices(context.Context, *connect.Request[invoicingv1.ListInvoicesRequest]) (*connect.Response[invoicingv1.ListInvoicesResponse], error) {
	return connect.NewResponse(&invoicingv1.ListInvoicesResponse{Invoices: a.invoices}), nil
}

func (a *salesAPI) GetBareMetalConsoleURL(context.Context, *connect.Request[baremetalv1.GetBareMetalConsoleURLRequest]) (*connect.Response[baremetalv1.GetBareMetalConsoleURLResponse], error) {
	return connect.NewResponse(a.console), nil
}

func (a *salesAPI) GetBareMetalInstance(context.Context, *connect.Request[baremetalv1.GetBareMetalInstanceRequest]) (*connect.Response[baremetalv1.GetBareMetalInstanceResponse], error) {
	return connect.NewResponse(&baremetalv1.GetBareMetalInstanceResponse{Instance: a.instance}), nil
}

type cliResult struct {
	stdout, stderr string
	code           int
}

// runSales runs one command against the fake API, answering its question with answer when a person
// is at the terminal.
func runSales(t *testing.T, api *salesAPI, terminal bool, answer string, args ...string) cliResult {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_ORGANIZATION", "METALHOST_PROJECT", "METALHOST_REGION", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	saved := stdinIsTerminal
	stdinIsTerminal = func(*cobra.Command) bool { return terminal }
	t.Cleanup(func() { stdinIsTerminal = saved })

	mux := http.NewServeMux()
	mux.Handle(baremetalv1connect.NewBareMetalServiceHandler(api))
	mux.Handle(baremetalv1connect.NewBareMetalCatalogServiceHandler(api))
	mux.Handle(baremetalv1connect.NewBareMetalOrderServiceHandler(api))
	mux.Handle(baremetalv1connect.NewBareMetalContractServiceHandler(api))
	mux.Handle(baremetalv1connect.NewBareMetalHandoverServiceHandler(api))
	mux.Handle(invoicingv1connect.NewInvoicingServiceHandler(api))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.paths = append(api.paths, r.URL.Path)
		mux.ServeHTTP(w, r)
	}))
	defer server.Close()

	cmd := NewRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader(answer))
	cmd.SetArgs(append([]string{"--config", filepath.Join(t.TempDir(), "config.yaml"), "--endpoint", server.URL, "baremetal"}, args...))
	code := HandleError(&stderr, cmd.Execute())
	return cliResult{stdout.String(), stderr.String(), code}
}

func requireText(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Fatalf("%s lacks %q:\n%s", what, w, got)
		}
	}
}

func orderablePreview() *baremetalv1.PreviewBareMetalOrderResponse {
	return &baremetalv1.PreviewBareMetalOrderResponse{
		Sku:        &baremetalv1.BareMetalSku{Name: "bare-metal-skus/example-1", DisplayName: "Example One", DatacenterDisplayName: "Example City"},
		Stock:      &baremetalv1.BareMetalStockInfo{State: baremetalv1.StockState_STOCK_STATE_SOLD_AHEAD, EtaBusinessDays: 7},
		TermMonths: 12, RenewalPolicy: baremetalv1.RenewalPolicy_RENEWAL_POLICY_MONTH_TO_MONTH,
		AgreementPath:    baremetalv1.AgreementPath_AGREEMENT_PATH_CLICK,
		CollectionMethod: baremetalv1.CollectionMethod_COLLECTION_METHOD_WALLET,
		TermsVersion:     "2026-01-01", TermsUrl: "https://example.com/terms", PriceListNumber: 9, AgreementPolicyVersion: "policy-1",
		Price: &baremetalv1.BareMetalPriceBreakdown{
			ServerMonthlyMinor: 44000, Ipv4MonthlyMinor: 1000, Ipv4Count: 1, MonthlyTotalMinor: 45000, PrepaymentMinor: 90000, Currency: "USD",
			PrepaymentExplanation: "It covers the last 2 months of the term.",
			MinimumCommitment:     &baremetalv1.BareMetalMinimumCommitment{TotalMinor: 540000, EndDate: "2027-12-31", Explanation: "The term runs through 31 December 2027."},
		},
	}
}

func testOrder(server string, line baremetalv1.OrderLineState) *baremetalv1.BareMetalOrder {
	return &baremetalv1.BareMetalOrder{
		Name: "bare-metal-orders/order-of-" + server, Reference: "ORD-" + server, State: baremetalv1.OrderState_ORDER_STATE_CONFIRMED,
		MonthlyTotalMinor: 45000, PrepaymentTotalMinor: 90000, Currency: "USD", Version: 4,
		NextAction: baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_DELIVER_SERVERS, NextActor: baremetalv1.OrderNextActor_ORDER_NEXT_ACTOR_METALHOST,
		Lines: []*baremetalv1.BareMetalOrderLine{{
			Id: "line", SkuName: "bare-metal-skus/example-1", TermMonths: 12, PublicIpv4PrefixLen: 32, State: line,
			Server: &baremetalv1.BareMetalServerSetup{Name: "bare-metal-instances/" + server},
		}},
	}
}

func orderAPI() *salesAPI {
	return &salesAPI{preview: orderablePreview(), place: func() (*baremetalv1.BareMetalOrder, error) {
		return testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD), nil
	}}
}

func orderArgs(extra ...string) []string {
	return append([]string{"order", "web-1", "--project", testProject, "--sku", "example-1", "--term", "12", "--accept-terms", "2026-01-01"}, extra...)
}

var stated = []string{"--yes", "--expect-monthly-minor", "45000", "--expect-prepayment-minor", "90000"}

func TestOrderSendsExactlyWhatWasPreviewed(t *testing.T) {
	api := orderAPI()
	script := filepath.Join(t.TempDir(), "user-data")
	if err := os.WriteFile(script, []byte("#cloud-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runSales(t, api, false, "", orderArgs(append([]string{"--os-image", "ubuntu-2404", "--hostname", "web", "--user", "ops", "--ssh-key-name", "keys/a",
		"--user-data-file", script, "--po-number", "PO-7", "--note", "rack it high", "--part", "cpu=silver", "--part", "drives=960x2:4"}, stated...)...)...)
	if got.code != 0 || len(api.placed) != 1 {
		t.Fatalf("code %d, %d placed:\n%s", got.code, len(api.placed), got.stderr)
	}
	server := &baremetalv1.BareMetalServerConfig{Name: "bare-metal-instances/web-1", OsImage: "ubuntu-2404", Hostname: "web", LinuxUsername: "ops",
		SshKeyNames: []string{"keys/a"}, UserData: "#cloud-config\n"}
	parts := []*baremetalv1.BareMetalBuildSelection{{GroupKey: "cpu", OptionKey: "silver", Quantity: 1}, {GroupKey: "drives", OptionKey: "960x2", Quantity: 4}}
	if want := (&baremetalv1.PreviewBareMetalOrderRequest{ProjectName: testProject, SkuName: "bare-metal-skus/example-1", TermMonths: 12,
		PublicIpv4PrefixLen: 32, Server: server, BuildSelections: parts}); !proto.Equal(api.previewed, want) {
		t.Fatalf("previewed %v\nwant %v", api.previewed, want)
	}
	key := api.placed[0].GetIdempotencyKey()
	if want := (&baremetalv1.PlaceBareMetalOrderRequest{ProjectName: testProject, SkuName: "bare-metal-skus/example-1", TermMonths: 12,
		PublicIpv4PrefixLen: 32, Server: server, BuildSelections: parts, PoNumber: "PO-7", CustomerNote: "rack it high",
		AcceptedTermsVersion: "2026-01-01", ExpectedStockState: baremetalv1.StockState_STOCK_STATE_SOLD_AHEAD, ExpectedEtaBusinessDays: 7,
		ExpectedMonthlyTotalMinor: 45000, ExpectedPrepaymentMinor: 90000, ExpectedPriceListNumber: 9,
		CollectionMethod: baremetalv1.CollectionMethod_COLLECTION_METHOD_WALLET, IdempotencyKey: key}); !proto.Equal(api.placed[0], want) {
		t.Fatalf("placed %v\nwant %v", api.placed[0], want)
	}
	if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(key) {
		t.Fatalf("key %q", key)
	}
	requireText(t, "stderr", got.stderr, "--idempotency-key "+key, "$450.00 before tax", "$900.00 before tax", "$5400.00 before tax",
		"It covers the last 2 months of the term. Once paid, it is not refunded if you cancel the order.", "The term runs through 31 December 2027.", "about 7 business days", "https://example.com/terms")
	// The order itself, with the server it is for, and nothing else goes to stdout.
	requireText(t, "stdout", got.stdout, "bare-metal-orders/order-of-web-1", "CONFIRMED", "LINES:", "web-1")
	if strings.Contains(got.stdout, "idempotency") {
		t.Fatalf("stdout:\n%s", got.stdout)
	}
}

func TestOrderAtASavedPrice(t *testing.T) {
	api := orderAPI()
	base := []string{"order", "web-1", "--project", testProject, "--saved-price", "saved-1", "--accept-terms", "2026-01-01"}
	if got := runSales(t, api, false, "", append(base, stated...)...); got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	p := api.placed[0]
	if p.GetBuildQuoteName() != "bare-metal-build-quotes/saved-1" || p.GetSkuName() != "" || p.GetTermMonths() != 0 || p.GetPublicIpv4PrefixLen() != 0 {
		t.Fatalf("placed %v", p)
	}
	api = orderAPI()
	if got := runSales(t, api, false, "", append(append(base, "--term", "12"), stated...)...); got.code != 2 || len(api.paths) != 0 {
		t.Fatalf("a term beside a saved price: code %d, calls %v", got.code, api.paths)
	}
}

// Whatever stops an order stops it before the request that places it, with exit code 2.
func TestOrderRefusesBeforePlacing(t *testing.T) {
	blocked := func(p *baremetalv1.PreviewBareMetalOrderResponse) {
		p.Blockers = []*baremetalv1.BareMetalOrderBlocker{{Reason: "AUTO_TOP_UP_REQUIRED", Message: "Turn on automatic top-up."}}
	}
	taken := func(p *baremetalv1.PreviewBareMetalOrderResponse) {
		p.Blockers = []*baremetalv1.BareMetalOrderBlocker{{Reason: "ALREADY_EXISTS", Message: "This server name was already used."}}
	}
	noTerms := []string{"order", "web-1", "--project", testProject, "--sku", "example-1", "--term", "12"}
	for _, tc := range []struct {
		name     string
		terminal bool
		change   func(*baremetalv1.PreviewBareMetalOrderResponse)
		args     []string
		want     []string
	}{
		{"yes without a price", true, nil, orderArgs("--yes"), []string{"--expect-monthly-minor 45000", "--expect-prepayment-minor 90000"}},
		{"nobody to ask and no price", false, nil, orderArgs(), []string{"--expect-monthly-minor 45000", "--expect-prepayment-minor 90000"}},
		{"only one price", false, nil, orderArgs("--yes", "--expect-monthly-minor", "45000"), []string{"--expect-prepayment-minor 90000"}},
		{"another monthly price", false, nil, orderArgs("--yes", "--expect-monthly-minor", "44999", "--expect-prepayment-minor", "90000"), []string{"monthly total is $450.00, not the $449.99"}},
		{"another prepayment, at a terminal", true, nil, orderArgs("--expect-prepayment-minor", "0"), []string{"advance payment is $900.00, not the $0.00"}},
		{"a blocker", false, blocked, orderArgs(stated...), []string{"Turn on automatic top-up. (AUTO_TOP_UP_REQUIRED)", "wallet auto-recharge"}},
		{"a name already taken", false, taken, orderArgs(stated...), []string{"ALREADY_EXISTS", "baremetal orders list"}},
		{"terms not accepted", true, nil, noTerms, []string{"https://example.com/terms", "--accept-terms 2026-01-01"}},
		{"older terms accepted", true, nil, append(noTerms, "--accept-terms", "2025-01-01"), []string{"version 2026-01-01, not 2025-01-01"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := orderAPI()
			if tc.change != nil {
				tc.change(api.preview)
			}
			got := runSales(t, api, tc.terminal, "y\n", tc.args...)
			if got.code != 2 || len(api.placed) != 0 || got.stdout != "" {
				t.Fatalf("code %d, %d placed, stdout %q:\n%s", got.code, len(api.placed), got.stdout, got.stderr)
			}
			requireText(t, "stderr", got.stderr, append(tc.want, "nothing was ordered")...)
		})
	}
}

func TestOrderAsksBeforePlacing(t *testing.T) {
	for _, tc := range []struct {
		answer string
		placed int
		code   int
	}{{"y\n", 1, 0}, {"\n", 0, 1}, {"no\n", 0, 1}, {"", 0, 1}} {
		api := orderAPI()
		got := runSales(t, api, true, tc.answer, orderArgs()...)
		if got.code != tc.code || len(api.placed) != tc.placed {
			t.Fatalf("answer %q: code %d, %d placed:\n%s", tc.answer, got.code, len(api.placed), got.stderr)
		}
		requireText(t, "question", got.stderr, "Order web-1 for $450.00 a month, with $900.00 paid in advance and a minimum commitment of $5400.00, all before tax? [y/N]")
	}
}

// Without an answer from the server the order may exist: say so, name the key, send nothing again.
func TestOrderWithoutAnAnswerIsNotSentAgain(t *testing.T) {
	for name, fail := range map[string]func() (*baremetalv1.BareMetalOrder, error){
		"connection dropped": func() (*baremetalv1.BareMetalOrder, error) { panic(http.ErrAbortHandler) },
		"internal error": func() (*baremetalv1.BareMetalOrder, error) {
			return nil, connect.NewError(connect.CodeInternal, errors.New("could not read the order back"))
		},
		"unavailable": func() (*baremetalv1.BareMetalOrder, error) {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("busy"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := orderAPI()
			api.place = fail
			got := runSales(t, api, false, "", orderArgs(append([]string{"--idempotency-key", testKey}, stated...)...)...)
			if got.code != 6 || len(api.placed) != 1 {
				t.Fatalf("code %d, %d placed:\n%s", got.code, len(api.placed), got.stderr)
			}
			_, last, _ := strings.Cut(got.stderr, "Error: ")
			requireText(t, "error", last, "we do not know whether the order was placed", "--idempotency-key "+testKey, "it will not order twice")
		})
	}
}

func TestOrderRefusedByTheServerIsNotUnknown(t *testing.T) {
	api := orderAPI()
	api.place = func() (*baremetalv1.BareMetalOrder, error) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("The price changed."))
	}
	got := runSales(t, api, false, "", orderArgs(stated...)...)
	if got.code != 2 || strings.Contains(got.stderr, "do not know") {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "The price changed.")
}

// Finishing an attempt whose answer was lost shows the order it made, on whatever page it is.
func TestOrderWithAnEarlierKeyShowsTheOrderItMade(t *testing.T) {
	held := baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD
	api := orderAPI()
	api.orders = []*baremetalv1.BareMetalOrder{testOrder("other", held), testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_CANCELLED), testOrder("web-1", held)}
	api.orders[2].Name = "bare-metal-orders/the-one"
	args := orderArgs(append([]string{"--idempotency-key", testKey}, stated...)...)
	got := runSales(t, api, false, "", args...)
	if got.code != 0 || len(api.placed) != 0 || api.previewed != nil {
		t.Fatalf("code %d, placed %v, previewed %v:\n%s", got.code, api.placed, api.previewed, got.stderr)
	}
	requireText(t, "stdout", got.stdout, "bare-metal-orders/the-one")
	requireText(t, "stderr", got.stderr, "already ordered, so nothing new was ordered")
	if api.listed[0].GetOrganizationName() != "organizations/acme" || api.listed[0].GetOpenOnly() {
		t.Fatalf("listed %v", api.listed[0])
	}

	// The name with another configuration is a mistake, not a retry.
	api.orders[2].Lines[0].TermMonths = 1
	if got = runSales(t, api, false, "", args...); got.code != 2 || len(api.placed) != 0 {
		t.Fatalf("code %d, placed %v:\n%s", got.code, api.placed, got.stderr)
	}

	// An attempt that never arrived is placed now, with its own key.
	api = orderAPI()
	if got = runSales(t, api, false, "", args...); got.code != 0 || len(api.placed) != 1 || api.placed[0].GetIdempotencyKey() != testKey {
		t.Fatalf("code %d, placed %v:\n%s", got.code, api.placed, got.stderr)
	}
}

// The key of an earlier order with other contents is refused: nothing was ordered now, and running
// the same command again cannot help.
func TestOrderWithTheKeyOfAnotherOrder(t *testing.T) {
	err := placeFailure(&reasonedError{
		err:  connect.NewError(connect.CodeAborted, errors.New("This key was used for another order.")),
		info: errorInfo{Reason: "CONFLICT", RequestID: "req-1"},
	}, testKey)
	var out bytes.Buffer
	if code := HandleError(&out, err); code != exitCodeFor(connect.CodeAborted) {
		t.Fatalf("code %d", code)
	}
	requireText(t, "stderr", out.String(), "used for another order. (CONFLICT)", "baremetal orders list", "leave out --idempotency-key", "req-1")
}

func TestOrderAnsweredWithACancelledOrder(t *testing.T) {
	api := orderAPI()
	api.place = func() (*baremetalv1.BareMetalOrder, error) {
		o := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_CANCELLED)
		o.State = baremetalv1.OrderState_ORDER_STATE_CANCELLED
		return o, nil
	}
	got := runSales(t, api, false, "", orderArgs(append([]string{"--idempotency-key", testKey}, stated...)...)...)
	if got.code != 2 {
		t.Fatalf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "is cancelled, so no server is coming", "leave out --idempotency-key")
}

func TestReplacedCommandsMakeNoRequest(t *testing.T) {
	for _, args := range [][]string{
		{"order", "web-1", "--host", "hosts/a", "--billing-mode", "monthly-1", "--autorenew", "--label", "a=b"},
		{"create", "web-1", "--host", "hosts/a"},
		{"offers", "--datacenter", "us-dal-1", "--all"},
		{"quote", "--host", "hosts/a", "--billing-mode", "monthly-1"},
	} {
		api := orderAPI()
		got := runSales(t, api, true, "y\n", args...)
		if got.code != 2 || len(api.paths) != 0 {
			t.Fatalf("%v: code %d, calls %v", args, got.code, api.paths)
		}
		requireText(t, "stderr", got.stderr, "bare-metal servers are ordered from the catalog: metalhost baremetal catalog list")
	}
}

func TestPreviewShowsPriceAndBlockers(t *testing.T) {
	api := orderAPI()
	args := []string{"preview", "--project", testProject, "--sku", "example-1", "--term", "12"}
	got := runSales(t, api, false, "", args...)
	if got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stdout", got.stdout, "Example One (example-1) in Example City", "$450.00 before tax", "--accept-terms 2026-01-01",
		"--yes --expect-monthly-minor 45000 --expect-prepayment-minor 90000")

	api.preview.Blockers = []*baremetalv1.BareMetalOrderBlocker{{Reason: "SOLD_OUT", Message: "This server is sold out."}, {Reason: "PAYMENT_METHOD_REQUIRED", Message: "Add a card."}}
	got = runSales(t, api, false, "", args...)
	requireText(t, "stdout", got.stdout, "cannot be ordered yet", "This server is sold out. (SOLD_OUT)", "Add a card. (PAYMENT_METHOD_REQUIRED)")

	got = runSales(t, api, false, "", append(args, "-o", "json")...)
	requireText(t, "json", got.stdout, `"PAYMENT_METHOD_REQUIRED"`, `"monthlyTotalMinor"`)
}

func TestInvalidOrderInputMakesNoRequest(t *testing.T) {
	for _, extra := range [][]string{
		{"--sku", "example-1"}, {"--term", "12"}, {"--sku", "example-1", "--term", "12", "--payment", "cash"},
		{"--sku", "example-1", "--term", "12", "--part", "cpu"}, {"--sku", "example-1", "--term", "12", "--part", "=silver"},
		{"--sku", "example-1", "--term", "12", "--part", "cpu=silver:0"}, {"--sku", "example-1", "--term", "12", "--part", "cpu=silver:two"},
	} {
		api := orderAPI()
		if got := runSales(t, api, false, "", append([]string{"preview", "--project", testProject}, extra...)...); got.code != 2 || len(api.paths) != 0 {
			t.Fatalf("%v: code %d, calls %v", extra, got.code, api.paths)
		}
	}
}

func TestCatalogTables(t *testing.T) {
	total := int64(30500)
	sku := &baremetalv1.BareMetalSku{Name: "bare-metal-skus/example-1", DisplayName: "Example One", DatacenterDisplayName: "Example City", GpuCount: 2, GpuModel: "gpu-x",
		Stock: &baremetalv1.BareMetalStockInfo{State: baremetalv1.StockState_STOCK_STATE_IN_STOCK},
		Offers: []*baremetalv1.BareMetalSkuOffer{{TermMonths: 1, MonthlyPriceMinor: 45000, Currency: "USD"},
			{TermMonths: 12, MonthlyPriceMinor: 30000, Currency: "USD", DefaultMonthlyTotalMinor: &total}}}
	api := &salesAPI{skus: []*baremetalv1.BareMetalSku{sku}, configurator: &baremetalv1.BareMetalConfigurator{Sku: sku, Groups: []*baremetalv1.BareMetalBuildGroup{{
		Key: "drives", Kind: baremetalv1.BuildGroupKind_BUILD_GROUP_KIND_COUNTED, MinTotal: 1, MaxTotal: 8,
		Options: []*baremetalv1.BareMetalBuildOption{{Key: "960gb", Label: "960 GB NVMe", DefaultQuantity: 2,
			Prices:   []*baremetalv1.BareMetalTermPrice{{TermMonths: 1, MonthlyMinor: 1500}, {TermMonths: 12, MonthlyMinor: 1200}},
			Requires: []*baremetalv1.BareMetalBuildRequirement{{GroupKey: "cpu", OptionKeys: []string{"gold", "silver"}}}}},
	}}}}
	got := runSales(t, api, false, "", "catalog", "list")
	requireText(t, "list", got.stdout, "MONTHLY FROM", "example-1", "Example City", "2x gpu-x", "in stock", "$305.00 (12 months)")
	if got = runSales(t, api, false, "", "catalog", "list", "-q"); got.stdout != "bare-metal-skus/example-1\n" {
		t.Fatalf("quiet list %q", got.stdout)
	}
	got = runSales(t, api, false, "", "catalog", "parts", "example-1", "--term", "12")
	requireText(t, "parts", got.stdout, "drives=960gb", "960 GB NVMe", "1 to 8 in all", "$12.00", "cpu=gold|silver")
	if got = runSales(t, api, false, "", "catalog", "parts", "example-1", "--term", "24"); got.code != 2 {
		t.Fatalf("a term that is not offered: code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "not offered for 24 months; it is offered for month to month, 12 months")
}

func TestOrdersListAndCancel(t *testing.T) {
	api := &salesAPI{orders: []*baremetalv1.BareMetalOrder{testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD), testOrder("db-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)}}
	got := runSales(t, api, false, "", "orders", "list", "--org", "acme", "--all", "--open")
	requireText(t, "list", got.stdout, "SERVER", "web-1", "db-1", "ORD-web-1", "CONFIRMED", "deliver servers", "$450.00", "$900.00")
	if r := api.listed[0]; r.GetOrganizationName() != "organizations/acme" || !r.GetOpenOnly() || r.GetProjectName() != "" {
		t.Fatalf("listed %v", r)
	}
	api.listed = nil
	runSales(t, api, false, "", "orders", "list", "--org", "elsewhere", "--project", testProject)
	if r := api.listed[0]; r.GetOrganizationName() != "organizations/acme" || r.GetProjectName() != testProject {
		t.Fatalf("listed %v", r)
	}
	if got = runSales(t, api, true, "n\n", "orders", "cancel", "o-1"); got.code != 1 || api.cancelled != nil {
		t.Fatalf("code %d, cancelled %v", got.code, api.cancelled)
	}
	requireText(t, "stderr", got.stderr, "$900.00 before tax. Once paid, it goes back to your wallet")
	api.orders[0].AgreementPolicyVersion = "policy-1"
	if got = runSales(t, api, false, "", "orders", "cancel", "o-1", "--yes"); got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "$900.00 before tax. Once paid, it is not refunded if you cancel the order.")
	if c := api.cancelled; c.GetName() != "bare-metal-orders/o-1" || c.GetExpectedVersion() != 4 || c.GetIdempotencyKey() == "" {
		t.Fatalf("cancelled %v", c)
	}
}

func contractAPI(owed int64) *salesAPI {
	return &salesAPI{
		contract: &baremetalv1.BareMetalCommitment{Name: "bare-metal-commitments/c-1", LeaseName: "bare-metal-instances/web-1", State: baremetalv1.CommitmentState_COMMITMENT_STATE_ACTIVE, Version: 3},
		endPreview: &baremetalv1.PreviewEndBareMetalServiceResponse{EffectiveDate: "2027-01-31", AmountOwedMinor: owed, RemainderRequired: owed > 0, Currency: "USD",
			DataStatement: "Copy your data first.", Version: 5},
	}
}

func TestContractEndSendsWhatWasPreviewed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		answer   string
		owed     int64
		args     []string
		ended    int
		code     int
		want     string
	}{
		{"at the term's end", true, "y\n", 0, nil, 1, 0, "End the service for web-1 on 2027-01-31?"},
		{"declined", true, "n\n", 0, nil, 0, 1, "aborted"},
		{"yes, nothing owed", false, "", 0, []string{"--now", "--yes"}, 1, 0, "Copy your data first."},
		{"owed, answered", true, "y\n", 123400, []string{"--now"}, 1, 0, "End the service for web-1 now and owe $1234.00 before tax?"},
		{"owed, yes alone", true, "", 123400, []string{"--now", "--yes"}, 0, 2, "--acknowledge-amount-minor 123400"},
		{"owed, piped answer", false, "y\n", 123400, []string{"--now"}, 0, 2, "--acknowledge-amount-minor 123400"},
		{"owed, stated", false, "", 123400, []string{"--now", "--yes", "--acknowledge-amount-minor", "123400"}, 1, 0, "$1234.00 before tax"},
		{"owed, another amount stated", false, "", 123400, []string{"--now", "--yes", "--acknowledge-amount-minor", "100"}, 0, 2, "not the $1.00 stated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := contractAPI(tc.owed)
			got := runSales(t, api, tc.terminal, tc.answer, append([]string{"contract", "end", "web-1"}, tc.args...)...)
			if got.code != tc.code || len(api.ended) != tc.ended {
				t.Fatalf("code %d, ended %v:\n%s", got.code, api.ended, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
			if api.asked.GetLeaseName() != "bare-metal-instances/web-1" {
				t.Fatalf("asked %v", api.asked)
			}
			if tc.ended == 0 {
				return
			}
			timing := baremetalv1.EndTiming_END_TIMING_EARLIEST_WITHOUT_EXTRA_CHARGE
			if len(tc.args) > 0 {
				timing = baremetalv1.EndTiming_END_TIMING_NOW
			}
			want := &baremetalv1.EndBareMetalServiceRequest{CommitmentName: "bare-metal-commitments/c-1", Timing: timing, ExpectedVersion: 5,
				AcknowledgedAmountMinor: tc.owed, IdempotencyKey: api.ended[0].GetIdempotencyKey()}
			if !proto.Equal(api.ended[0], want) || want.IdempotencyKey == "" {
				t.Fatalf("ended %v\nwant %v", api.ended[0], want)
			}
		})
	}
}

func TestContractEndWithoutAnAnswerSaysWhereToLook(t *testing.T) {
	api := contractAPI(0)
	api.endErr = connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	got := runSales(t, api, false, "", "contract", "end", "web-1", "--yes")
	if got.code != 6 || len(api.ended) != 1 {
		t.Fatalf("code %d, ended %v", got.code, api.ended)
	}
	requireText(t, "stderr", got.stderr, "we do not know whether the service was ended", "metalhost baremetal contract get web-1")
}

func TestContractKeepAndItsOwnName(t *testing.T) {
	api := contractAPI(0)
	if got := runSales(t, api, false, "", "contract", "keep", "bare-metal-commitments/c-1"); got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	if api.asked.GetName() != "bare-metal-commitments/c-1" || api.kept.GetExpectedVersion() != 3 {
		t.Fatalf("asked %v, kept %v", api.asked, api.kept)
	}
}

func TestAutorenewOffSaysWhatFollows(t *testing.T) {
	api := &salesAPI{}
	got := runSales(t, api, true, "n\n", "autorenew-off", "web-1")
	requireText(t, "stderr", got.stderr, "cannot be turned back on", "billed by the hour")
	if got.code != 1 || api.renewalOff != nil {
		t.Fatalf("declined: code %d, sent %v", got.code, api.renewalOff)
	}
	got = runSales(t, api, false, "", "autorenew-off", "web-1", "--yes")
	if got.code != 0 || api.renewalOff.GetLeaseName() != "bare-metal-instances/web-1" || api.renewalOff.GetAutorenew() {
		t.Fatalf("code %d, sent %v", got.code, api.renewalOff)
	}
	requireText(t, "stdout", got.stdout, "prepaid until 2027-01-31. From then on it is billed by the hour")
	api.charged = true
	got = runSales(t, api, false, "", "autorenew-off", "web-1", "--yes")
	requireText(t, "stdout", got.stdout, "next term was already charged", "prepaid until 2027-01-31")
}

func TestHandoverAccept(t *testing.T) {
	api := &salesAPI{handover: &baremetalv1.BareMetalHandover{LeaseName: "bare-metal-instances/web-1", CanAccept: true, ReadyNoticeCount: 2}}
	if got := runSales(t, api, true, "y\n", "handover", "accept", "web-1"); got.code != 0 || api.accepted.GetExpectedReadyNoticeCount() != 2 {
		t.Fatalf("code %d, accepted %v:\n%s", got.code, api.accepted, got.stderr)
	}
	api.accepted, api.handover.CanAccept = nil, false
	if got := runSales(t, api, true, "y\n", "handover", "accept", "web-1"); got.code != 2 || api.accepted != nil {
		t.Fatalf("not ready: code %d, accepted %v", got.code, api.accepted)
	}
	api.handover.AcceptedAtUnix = 1700000000
	if got := runSales(t, api, true, "", "handover", "accept", "web-1"); got.code != 0 || api.accepted != nil {
		t.Fatalf("already accepted: code %d, accepted %v", got.code, api.accepted)
	}
}

func TestInvoicesList(t *testing.T) {
	api := &salesAPI{invoices: []*invoicingv1.Invoice{{Name: "invoices/i-1", Number: "INV-1", Status: invoicingv1.InvoiceStatus_INVOICE_STATUS_OPEN,
		TotalMinor: 45000, AmountDueMinor: 45000, DueDate: "2027-01-15", Currency: "USD"}}}
	got := runSales(t, api, false, "", "invoices", "list", "--org", "acme")
	requireText(t, "stdout", got.stdout, "INV-1", "i-1", "OPEN", "$450.00", "2027-01-15")
}

// A server on a contract shows it as a word, not as the number of an unknown enum value.
func TestCommittedServerIsLabelled(t *testing.T) {
	api := &salesAPI{instance: &baremetalv1.BareMetalInstance{Name: "bare-metal-instances/web-1", BillingMode: computev1.BillingMode_BILLING_MODE_COMMITTED}}
	got := runSales(t, api, false, "", "get", "web-1")
	requireText(t, "stdout", got.stdout, "COMMITTED")
}

func TestConsolePrintsTheViewerAddress(t *testing.T) {
	api := &salesAPI{console: &baremetalv1.GetBareMetalConsoleURLResponse{ViewerUrl: "https://viewer.example.com/once"}}
	got := runSales(t, api, false, "", "console", "web-1")
	requireText(t, "stdout", got.stdout, "https://viewer.example.com/once", "within 60 seconds. It works once.")
	got = runSales(t, api, false, "", "console", "web-1", "-o", "json")
	if strings.Contains(got.stdout, "60 seconds") {
		t.Fatalf("json output carries prose:\n%s", got.stdout)
	}
}

func TestQuoteSaysWhereToAcceptIt(t *testing.T) {
	quote := &baremetalv1.BareMetalQuote{Name: "bare-metal-quotes/q-1", OrganizationName: "organizations/acme", State: baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_SENT}
	if got := acceptPage("https://api.example.com", quote); got != "https://app.example.com/o/acme/orders/quotes/q-1" {
		t.Fatalf("page %q", got)
	}
	if got := acceptPage("http://127.0.0.1:8080", quote); got != "" {
		t.Fatalf("an installation whose web app is not known: %q", got)
	}
	quote.State = baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_EXPIRED
	if got := acceptPage("https://api.example.com", quote); got != "" {
		t.Fatalf("an expired quote is offered at %q", got)
	}
}
