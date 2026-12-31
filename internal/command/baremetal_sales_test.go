package command

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/AES-Services/metalhost-cli/internal/output"
	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1/baremetalv1connect"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
	invoicingv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1/invoicingv1connect"
	projectv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1/projectv1connect"
)

const (
	testProject = "organizations/acme/projects/main"
	testSSHKey  = "projects/main/ssh-keys/laptop"
	// testEndpoint is no real host: requests to it go to the fake API.
	testEndpoint = "https://api.example.test"
	testKey      = "11111111-2222-4333-8444-555555555555"
)

// salesAPI is a fake API: each field answers one method, and every request is recorded.
type salesAPI struct {
	baremetalv1connect.UnimplementedBareMetalServiceHandler
	baremetalv1connect.UnimplementedBareMetalCatalogServiceHandler
	baremetalv1connect.UnimplementedBareMetalOrderServiceHandler
	baremetalv1connect.UnimplementedBareMetalContractServiceHandler
	baremetalv1connect.UnimplementedBareMetalHandoverServiceHandler
	invoicingv1connect.UnimplementedInvoicingServiceHandler
	projectv1connect.UnimplementedProjectServiceHandler

	paths  []string
	stdout io.Writer // where results go instead of cliResult.stdout

	project *projectv1.Project

	preview          *baremetalv1.PreviewBareMetalOrderResponse
	previewed        *baremetalv1.PreviewBareMetalOrderRequest
	refusal          error
	place            func() (*baremetalv1.BareMetalOrder, error)
	placed           []*baremetalv1.PlaceBareMetalOrderRequest
	orders           []*baremetalv1.BareMetalOrder
	listed           []*baremetalv1.ListBareMetalOrdersRequest
	cancelled        *baremetalv1.CancelBareMetalOrderRequest
	cancelErr        error
	retried          *baremetalv1.RetryBareMetalOrderPaymentRequest
	cancelledServers []*baremetalv1.CancelDelayedBareMetalServerRequest

	savedPrice  *baremetalv1.BareMetalBuildQuote
	savedPrices []*baremetalv1.BareMetalBuildQuote
	readPrice   *baremetalv1.GetBareMetalBuildQuoteRequest
	deleted     *baremetalv1.DeleteBareMetalBuildQuoteRequest
	quote       *baremetalv1.BareMetalQuote
	acceptance  *baremetalv1.PreviewBareMetalQuoteAcceptanceResponse
	acceptErr   error
	acceptAsked int

	contract   *baremetalv1.BareMetalCommitment
	asked      *baremetalv1.GetBareMetalCommitmentRequest
	endPreview *baremetalv1.PreviewEndBareMetalServiceResponse
	previewErr error
	endErr     error
	ended      []*baremetalv1.EndBareMetalServiceRequest
	kept       *baremetalv1.CancelEndBareMetalServiceRequest
	keepErr    error

	renewalOff *baremetalv1.SetBareMetalAutorenewRequest
	charged    bool

	handover *baremetalv1.BareMetalHandover
	accepted *baremetalv1.AcceptBareMetalServerRequest
	reported *baremetalv1.ReportBareMetalHandoverProblemRequest

	configurator *baremetalv1.BareMetalConfigurator
	skus         []*baremetalv1.BareMetalSku
	skusNext     string
	skusAsked    *baremetalv1.ListBareMetalSkusRequest
	invoices     []*invoicingv1.Invoice
	invoicesFor  *invoicingv1.ListInvoicesRequest
	invoice      *invoicingv1.Invoice
	console      *baremetalv1.GetBareMetalConsoleURLResponse
	instance     *baremetalv1.BareMetalInstance
	released     []string
	reinstalled  []*baremetalv1.ReinstallBareMetalRequest
	deletedISOs  []*baremetalv1.DeleteBareMetalISORequest
	powered      []*baremetalv1.SetBareMetalPowerRequest
	renewalKeys  []string
	renewErr     error
	restarted    []string
}

func (a *salesAPI) PreviewBareMetalOrder(_ context.Context, r *connect.Request[baremetalv1.PreviewBareMetalOrderRequest]) (*connect.Response[baremetalv1.PreviewBareMetalOrderResponse], error) {
	a.previewed = r.Msg
	if a.refusal != nil {
		return nil, a.refusal
	}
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
	if a.cancelErr != nil {
		return nil, a.cancelErr
	}
	return connect.NewResponse(&baremetalv1.CancelBareMetalOrderResponse{Order: a.orders[0]}), nil
}

func (a *salesAPI) CancelDelayedBareMetalServer(_ context.Context, r *connect.Request[baremetalv1.CancelDelayedBareMetalServerRequest]) (*connect.Response[baremetalv1.CancelDelayedBareMetalServerResponse], error) {
	a.cancelledServers = append(a.cancelledServers, r.Msg)
	if a.cancelErr != nil {
		return nil, a.cancelErr
	}
	return connect.NewResponse(&baremetalv1.CancelDelayedBareMetalServerResponse{Order: a.orders[0]}), nil
}

func (a *salesAPI) GetBareMetalCommitment(_ context.Context, r *connect.Request[baremetalv1.GetBareMetalCommitmentRequest]) (*connect.Response[baremetalv1.GetBareMetalCommitmentResponse], error) {
	a.asked = r.Msg
	if r.Msg.GetName() != a.contract.GetName() && r.Msg.GetLeaseName() != a.contract.GetLeaseName() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such contract"))
	}
	return connect.NewResponse(&baremetalv1.GetBareMetalCommitmentResponse{Commitment: a.contract}), nil
}

func (a *salesAPI) PreviewEndBareMetalService(context.Context, *connect.Request[baremetalv1.PreviewEndBareMetalServiceRequest]) (*connect.Response[baremetalv1.PreviewEndBareMetalServiceResponse], error) {
	if a.previewErr != nil {
		return nil, a.previewErr
	}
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
	if a.keepErr != nil {
		return nil, a.keepErr
	}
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

func (a *salesAPI) ReportBareMetalHandoverProblem(_ context.Context, r *connect.Request[baremetalv1.ReportBareMetalHandoverProblemRequest]) (*connect.Response[baremetalv1.ReportBareMetalHandoverProblemResponse], error) {
	a.reported = r.Msg
	return connect.NewResponse(&baremetalv1.ReportBareMetalHandoverProblemResponse{Handover: a.handover}), nil
}

func (a *salesAPI) RetryBareMetalOrderPayment(_ context.Context, r *connect.Request[baremetalv1.RetryBareMetalOrderPaymentRequest]) (*connect.Response[baremetalv1.RetryBareMetalOrderPaymentResponse], error) {
	a.retried = r.Msg
	return connect.NewResponse(&baremetalv1.RetryBareMetalOrderPaymentResponse{Order: a.orders[0]}), nil
}

func (a *salesAPI) GetBareMetalBuildQuote(_ context.Context, r *connect.Request[baremetalv1.GetBareMetalBuildQuoteRequest]) (*connect.Response[baremetalv1.GetBareMetalBuildQuoteResponse], error) {
	a.readPrice = r.Msg
	return connect.NewResponse(&baremetalv1.GetBareMetalBuildQuoteResponse{Quote: a.savedPrice}), nil
}

func (a *salesAPI) ListBareMetalBuildQuotes(context.Context, *connect.Request[baremetalv1.ListBareMetalBuildQuotesRequest]) (*connect.Response[baremetalv1.ListBareMetalBuildQuotesResponse], error) {
	return connect.NewResponse(&baremetalv1.ListBareMetalBuildQuotesResponse{Quotes: a.savedPrices}), nil
}

func (a *salesAPI) DeleteBareMetalBuildQuote(_ context.Context, r *connect.Request[baremetalv1.DeleteBareMetalBuildQuoteRequest]) (*connect.Response[baremetalv1.DeleteBareMetalBuildQuoteResponse], error) {
	a.deleted = r.Msg
	return connect.NewResponse(&baremetalv1.DeleteBareMetalBuildQuoteResponse{}), nil
}

func (a *salesAPI) GetBareMetalQuote(context.Context, *connect.Request[baremetalv1.GetBareMetalQuoteRequest]) (*connect.Response[baremetalv1.GetBareMetalQuoteResponse], error) {
	return connect.NewResponse(&baremetalv1.GetBareMetalQuoteResponse{Quote: a.quote}), nil
}

func (a *salesAPI) PreviewBareMetalQuoteAcceptance(_ context.Context, r *connect.Request[baremetalv1.PreviewBareMetalQuoteAcceptanceRequest]) (*connect.Response[baremetalv1.PreviewBareMetalQuoteAcceptanceResponse], error) {
	a.acceptAsked++
	if a.acceptErr != nil {
		return nil, a.acceptErr
	}
	if r.Msg.GetName() != a.quote.GetName() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("another quote"))
	}
	return connect.NewResponse(a.acceptance), nil
}

func (a *salesAPI) GetProject(_ context.Context, r *connect.Request[projectv1.GetProjectRequest]) (*connect.Response[projectv1.GetProjectResponse], error) {
	if r.Msg.GetName() != a.project.GetName() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such project"))
	}
	return connect.NewResponse(&projectv1.GetProjectResponse{Project: a.project}), nil
}

func (a *salesAPI) ListBareMetalSkus(_ context.Context, r *connect.Request[baremetalv1.ListBareMetalSkusRequest]) (*connect.Response[baremetalv1.ListBareMetalSkusResponse], error) {
	a.skusAsked = r.Msg
	return connect.NewResponse(&baremetalv1.ListBareMetalSkusResponse{Skus: a.skus, NextPageToken: a.skusNext}), nil
}

func (a *salesAPI) GetBareMetalConfigurator(context.Context, *connect.Request[baremetalv1.GetBareMetalConfiguratorRequest]) (*connect.Response[baremetalv1.GetBareMetalConfiguratorResponse], error) {
	return connect.NewResponse(&baremetalv1.GetBareMetalConfiguratorResponse{Configurator: a.configurator}), nil
}

func (a *salesAPI) ListInvoices(_ context.Context, r *connect.Request[invoicingv1.ListInvoicesRequest]) (*connect.Response[invoicingv1.ListInvoicesResponse], error) {
	a.invoicesFor = r.Msg
	return connect.NewResponse(&invoicingv1.ListInvoicesResponse{Invoices: a.invoices}), nil
}

func (a *salesAPI) GetInvoice(context.Context, *connect.Request[invoicingv1.GetInvoiceRequest]) (*connect.Response[invoicingv1.GetInvoiceResponse], error) {
	return connect.NewResponse(&invoicingv1.GetInvoiceResponse{Invoice: a.invoice}), nil
}

func (a *salesAPI) RenewBareMetalNow(_ context.Context, r *connect.Request[baremetalv1.RenewBareMetalNowRequest]) (*connect.Response[baremetalv1.RenewBareMetalNowResponse], error) {
	a.renewalKeys = append(a.renewalKeys, r.Header().Get("Idempotency-Key"))
	if a.renewErr != nil {
		return nil, a.renewErr
	}
	return connect.NewResponse(&baremetalv1.RenewBareMetalNowResponse{Instance: a.instance, ChargedAmountMinor: 142500}), nil
}

func (a *salesAPI) EnterBareMetalRescueMode(_ context.Context, r *connect.Request[baremetalv1.EnterBareMetalRescueModeRequest]) (*connect.Response[baremetalv1.EnterBareMetalRescueModeResponse], error) {
	a.restarted = append(a.restarted, "rescue "+r.Msg.GetName()+" "+r.Msg.GetRescueImageUrl())
	return connect.NewResponse(&baremetalv1.EnterBareMetalRescueModeResponse{Instance: &baremetalv1.BareMetalInstance{Name: r.Msg.GetName()}}), nil
}

func (a *salesAPI) ExitBareMetalRescueMode(_ context.Context, r *connect.Request[baremetalv1.ExitBareMetalRescueModeRequest]) (*connect.Response[baremetalv1.ExitBareMetalRescueModeResponse], error) {
	a.restarted = append(a.restarted, "disk "+r.Msg.GetName())
	return connect.NewResponse(&baremetalv1.ExitBareMetalRescueModeResponse{Instance: &baremetalv1.BareMetalInstance{Name: r.Msg.GetName()}}), nil
}

func (a *salesAPI) SetBareMetalBootDevice(_ context.Context, r *connect.Request[baremetalv1.SetBareMetalBootDeviceRequest]) (*connect.Response[baremetalv1.SetBareMetalBootDeviceResponse], error) {
	a.restarted = append(a.restarted, output.EnumName(r.Msg.GetDevice())+" "+r.Msg.GetName())
	return connect.NewResponse(&baremetalv1.SetBareMetalBootDeviceResponse{Instance: &baremetalv1.BareMetalInstance{Name: r.Msg.GetName()}}), nil
}

func (a *salesAPI) GetBareMetalConsoleURL(context.Context, *connect.Request[baremetalv1.GetBareMetalConsoleURLRequest]) (*connect.Response[baremetalv1.GetBareMetalConsoleURLResponse], error) {
	return connect.NewResponse(a.console), nil
}

func (a *salesAPI) GetBareMetalInstance(context.Context, *connect.Request[baremetalv1.GetBareMetalInstanceRequest]) (*connect.Response[baremetalv1.GetBareMetalInstanceResponse], error) {
	if a.instance == nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("not found"))
	}
	return connect.NewResponse(&baremetalv1.GetBareMetalInstanceResponse{Instance: a.instance}), nil
}

// ReleaseBareMetalInstance answers success for a server that does not exist, as the real API does.
func (a *salesAPI) ReleaseBareMetalInstance(_ context.Context, r *connect.Request[baremetalv1.ReleaseBareMetalInstanceRequest]) (*connect.Response[baremetalv1.ReleaseBareMetalInstanceResponse], error) {
	a.released = append(a.released, r.Msg.GetName())
	return connect.NewResponse(&baremetalv1.ReleaseBareMetalInstanceResponse{}), nil
}

func (a *salesAPI) ReinstallBareMetal(_ context.Context, r *connect.Request[baremetalv1.ReinstallBareMetalRequest]) (*connect.Response[baremetalv1.ReinstallBareMetalResponse], error) {
	a.reinstalled = append(a.reinstalled, r.Msg)
	return connect.NewResponse(&baremetalv1.ReinstallBareMetalResponse{Instance: a.instance}), nil
}

func (a *salesAPI) SetBareMetalPower(_ context.Context, r *connect.Request[baremetalv1.SetBareMetalPowerRequest]) (*connect.Response[baremetalv1.SetBareMetalPowerResponse], error) {
	a.powered = append(a.powered, r.Msg)
	return connect.NewResponse(&baremetalv1.SetBareMetalPowerResponse{Instance: &baremetalv1.BareMetalInstance{Name: r.Msg.GetName()}}), nil
}

func (a *salesAPI) DeleteBareMetalISO(_ context.Context, r *connect.Request[baremetalv1.DeleteBareMetalISORequest]) (*connect.Response[baremetalv1.DeleteBareMetalISOResponse], error) {
	a.deletedISOs = append(a.deletedISOs, r.Msg)
	return connect.NewResponse(&baremetalv1.DeleteBareMetalISOResponse{}), nil
}

// apiError is an error as the API sends it, with its reason and metadata.
func apiError(t *testing.T, code connect.Code, reason, message string, metadata map[string]string) error {
	t.Helper()
	detail, err := connect.NewErrorDetail(&anypb.Any{TypeUrl: "type.googleapis.com/google.rpc.ErrorInfo", Value: errorInfoDetail(reason, metadata)})
	if err != nil {
		t.Fatal(err)
	}
	out := connect.NewError(code, errors.New(message))
	out.AddDetail(detail)
	return out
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
	mux.Handle(projectv1connect.NewProjectServiceHandler(api))
	server := restServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.paths = append(api.paths, r.URL.Path)
		mux.ServeHTTP(w, r)
	}))
	defer server.Close()
	// Under a public address, so that the web app's is known.
	reachAt(t, server)

	cmd := NewRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	if api.stdout != nil {
		cmd.SetOut(api.stdout)
	}
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader(answer))
	cmd.SetArgs(append([]string{"--config", filepath.Join(t.TempDir(), "config.yaml"), "--endpoint", testEndpoint, "baremetal"}, args...))
	code := HandleError(&stderr, cmd.Execute())
	return cliResult{stdout.String(), stderr.String(), code}
}

// reachAt sends the CLI's requests to server, whatever address they are for.
func reachAt(t *testing.T, server *httptest.Server) {
	t.Helper()
	saved := http.DefaultTransport
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	// The server speaks no TLS; the endpoint is https:// all the same, because nothing else is accepted.
	http.DefaultTransport = &http.Transport{DialContext: dial, DialTLSContext: dial}
	t.Cleanup(func() { http.DefaultTransport = saved })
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
		OrganizationName: "organizations/acme", ProjectName: testProject, CollectionMethod: baremetalv1.CollectionMethod_COLLECTION_METHOD_WALLET,
		MonthlyTotalMinor: 45000, PrepaymentTotalMinor: 90000, Currency: "USD", Version: 4,
		NextAction: baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_DELIVER_SERVERS, NextActor: baremetalv1.OrderNextActor_ORDER_NEXT_ACTOR_METALHOST,
		Lines: []*baremetalv1.BareMetalOrderLine{{
			Id: "line", SkuName: "bare-metal-skus/example-1", TermMonths: 12, PublicIpv4PrefixLen: 32, State: line,
			Server: &baremetalv1.BareMetalServerSetup{Name: "bare-metal-instances/" + server, OsImage: "ubuntu-26-04", LinuxUsername: "ubuntu", SshKeyNames: []string{testSSHKey}},
		}},
	}
}

func orderAPI() *salesAPI {
	return &salesAPI{preview: orderablePreview(), place: func() (*baremetalv1.BareMetalOrder, error) {
		return testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD), nil
	}}
}

func orderArgs(extra ...string) []string {
	return append([]string{"order", "web-1", "--project", testProject, "--sku", "example-1", "--term", "12", "--accept-terms", "2026-01-01", "--ssh-key-name", testSSHKey}, extra...)
}

var stated = []string{"--yes", "--expect-monthly-minor", "45000", "--expect-prepayment-minor", "90000"}

func TestOrderSendsExactlyWhatWasPreviewed(t *testing.T) {
	api := orderAPI()
	script := filepath.Join(t.TempDir(), "user-data")
	if err := os.WriteFile(script, []byte("#cloud-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runSales(t, api, false, "", orderArgs(append([]string{"--os-image", "debian-12", "--hostname", "web", "--user", "ops", "--ssh-key-name", "projects/main/ssh-keys/desk",
		"--user-data-file", script, "--po-number", "PO-7", "--note", "rack it high", "--part", "cpu=silver", "--part", "drives=960x2:4"}, stated...)...)...)
	if got.code != 0 || len(api.placed) != 1 {
		t.Fatalf("code %d, %d placed:\n%s", got.code, len(api.placed), got.stderr)
	}
	server := &baremetalv1.BareMetalServerConfig{Name: "bare-metal-instances/web-1", OsImage: "debian-12", Hostname: "web", LinuxUsername: "ops",
		SshKeyNames: []string{testSSHKey, "projects/main/ssh-keys/desk"}, UserData: "#cloud-config\n"}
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
		"It covers the last 2 months of the term. Once paid, it goes back to your wallet if you cancel the order before it is confirmed. After that you cannot get it back by cancelling", "The term runs through 31 December 2027.", "about 7 business days", "https://example.com/terms",
		"debian-12", "ops, with SSH key "+testSSHKey+", projects/main/ssh-keys/desk", script)
	// The order itself, with the server it is for, and nothing else goes to stdout.
	requireText(t, "stdout", got.stdout, "bare-metal-orders/order-of-web-1", "CONFIRMED", "LINES:", "web-1")
	if strings.Contains(got.stdout, "idempotency") {
		t.Fatalf("stdout:\n%s", got.stdout)
	}
}

// `get ssh-key` shows a key by the last part of its name, and the API knows it by its whole name.
func TestOrderTakesAnSSHKeyAsItIsListed(t *testing.T) {
	for _, project := range []string{testProject, "projects/main", testProject + " "} {
		whole := strings.TrimSpace(project) + "/ssh-keys/laptop"
		args := append([]string{"order", "web-1", "--project", project, "--sku", "example-1", "--term", "12", "--accept-terms", "2026-01-01",
			"--ssh-key-name", "laptop", "--idempotency-key", testKey}, stated...)
		api := orderAPI()
		api.project = &projectv1.Project{Name: project, Parent: "organizations/acme"}
		got := runSales(t, api, false, "", args...)
		if got.code != 0 || len(api.placed) != 1 {
			t.Fatalf("%q: code %d, %d placed:\n%s", project, got.code, len(api.placed), got.stderr)
		}
		requireText(t, "summary", got.stderr, "ubuntu, with SSH key "+whole)
		for _, sent := range []*baremetalv1.BareMetalServerConfig{api.previewed.GetServer(), api.placed[0].GetServer()} {
			if keys := sent.GetSshKeyNames(); len(keys) != 1 || keys[0] != whole {
				t.Fatalf("%q: sent %q, want %q", project, keys, whole)
			}
		}

		// The order it made is then recognised by the same short name.
		order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)
		order.ProjectName, order.Lines[0].Server.SshKeyNames = strings.TrimSpace(project), []string{whole}
		api.orders, api.placed = []*baremetalv1.BareMetalOrder{order}, nil
		if got = runSales(t, api, false, "", args...); got.code != 0 || len(api.placed) != 0 {
			t.Fatalf("%q, again: code %d, %d placed:\n%s", project, got.code, len(api.placed), got.stderr)
		}
	}
}

func TestOrderAtASavedPrice(t *testing.T) {
	api := orderAPI()
	base := []string{"order", "web-1", "--project", testProject, "--saved-price", "saved-1", "--accept-terms", "2026-01-01", "--ssh-key-name", testSSHKey}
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
	soldOut := func(p *baremetalv1.PreviewBareMetalOrderResponse) {
		p.Blockers = []*baremetalv1.BareMetalOrderBlocker{{Reason: "SOLD_OUT", Message: "This server is sold out."}, {Reason: "QUOTA_EXCEEDED", Message: "You've reached a quota limit."}}
	}
	noTerms := []string{"order", "web-1", "--project", testProject, "--sku", "example-1", "--term", "12", "--ssh-key-name", testSSHKey}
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
		{"a name already taken", false, taken, orderArgs(stated...), []string{"(ALREADY_EXISTS)", "baremetal orders list"}},
		{"sold out, and over the quota", false, soldOut, orderArgs(stated...), []string{"(SOLD_OUT)", "(QUOTA_EXCEEDED)"}},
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

// A server nobody could sign in to is refused before anything is sent.
func TestOrderNeedsAWayToSignIn(t *testing.T) {
	dir := t.TempDir()
	script, blank := filepath.Join(dir, "script"), filepath.Join(dir, "blank")
	for path, text := range map[string]string{script: "#!/bin/sh\ntrue\n", blank: " \n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := append([]string{"order", "web-1", "--project", testProject, "--sku", "example-1", "--term", "12", "--accept-terms", "2026-01-01"}, stated...)
	for _, tc := range []struct {
		name  string
		extra []string
		want  string // of the refusal, or "" when the order is placed
	}{
		{"nothing given", nil, "choose at least one SSH key with --ssh-key-name"},
		{"an empty key", []string{"--ssh-key-name", " "}, "nobody could sign in to the server"},
		{"an empty script", []string{"--user-data-file", blank}, "is empty"},
		{"a key", []string{"--ssh-key-name", testSSHKey}, ""},
		{"a script", []string{"--user-data-file", script}, ""},
		{"no operating system", []string{"--os-image", "none"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := orderAPI()
			got := runSales(t, api, false, "", append(base, tc.extra...)...)
			if tc.want == "" {
				if got.code != 0 || len(api.placed) != 1 {
					t.Fatalf("code %d, %d placed:\n%s", got.code, len(api.placed), got.stderr)
				}
				return
			}
			if got.code != 2 || len(api.paths) != 0 {
				t.Fatalf("code %d, calls %v:\n%s", got.code, api.paths, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "nothing was ordered", tc.want)
		})
	}
}

// What is installed when nothing is said is shown before the question, and is what is ordered.
func TestOrderShowsHowTheServerIsSetUp(t *testing.T) {
	api := orderAPI()
	got := runSales(t, api, true, "n\n", orderArgs()...)
	summary, _, asked := strings.Cut(got.stderr, "[y/N]")
	if !asked || got.code != 1 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "summary", summary, "Operating system:", "ubuntu-26-04", "Login:", "ubuntu, with SSH key "+testSSHKey)
	runSales(t, api, true, "y\n", orderArgs()...)
	if s := api.placed[0].GetServer(); s.GetOsImage() != "ubuntu-26-04" || s.GetLinuxUsername() != "ubuntu" {
		t.Fatalf("placed %v", s)
	}
}

func TestOrderSaysWhatTheWalletNeeds(t *testing.T) {
	api := orderAPI()
	api.preview.Wallet = &baremetalv1.BareMetalOrderWalletPreview{PrepaymentShortfallMinor: 12300, EstimatedAutoTopUpMinor: 20000}
	got := runSales(t, api, true, "n\n", orderArgs()...)
	requireText(t, "stderr", got.stderr, "The wallet needs $123.00 more for it; automatic top-up will charge your card about $200.00")
	if strings.Contains(got.stderr, "promotional") {
		t.Fatalf("speaks of credit that is not there:\n%s", got.stderr)
	}

	// A wallet that looks full can still have too little.
	api.preview.Wallet = &baremetalv1.BareMetalOrderWalletPreview{BalanceMinor: 100000, PromotionalMinor: 100000, PrepaymentShortfallMinor: 90000}
	got = runSales(t, api, true, "n\n", orderArgs()...)
	requireText(t, "stderr", got.stderr, "The wallet needs $900.00 more for it. The $1000.00 of promotional credit in it cannot pay for servers")
}

// Somebody who locks himself out of a server without a remote console can only reinstall it.
func TestOrderSaysThatThereIsNoRemoteConsole(t *testing.T) {
	api := orderAPI()
	for console, said := range map[baremetalv1.RemoteConsole]bool{
		baremetalv1.RemoteConsole_REMOTE_CONSOLE_NONE: true, baremetalv1.RemoteConsole_REMOTE_CONSOLE_AVAILABLE: false, baremetalv1.RemoteConsole_REMOTE_CONSOLE_UNSPECIFIED: false,
	} {
		api.preview.Sku.RemoteConsole = console
		if got := runSales(t, api, true, "n\n", orderArgs()...); strings.Contains(got.stderr, "only a reinstall helps, and that wipes its OS disk") != said {
			t.Fatalf("%s:\n%s", console, got.stderr)
		}
	}
}

// A mistyped output format stops a command before it changes anything, wherever the format is set.
func TestUnknownFormatMakesNoRequest(t *testing.T) {
	for name, args := range map[string][]string{
		"order":        orderArgs(append([]string{"-o", "yml"}, stated...)...),
		"contract end": {"contract", "end", "web-1", "--yes", "-o", "yml"},
	} {
		api := orderAPI()
		api.contract, api.endPreview = contractAPI(0).contract, contractAPI(0).endPreview
		got := runSales(t, api, false, "", args...)
		if got.code != 2 || len(api.paths) != 0 {
			t.Fatalf("%s: code %d, calls %v:\n%s", name, got.code, api.paths, got.stderr)
		}
		requireText(t, name, got.stderr, `unknown output format "yml"`)
	}

	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("current_profile: dev\nprofiles:\n  dev:\n    format: yml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	api := orderAPI()
	if got := runSales(t, api, false, "", append([]string{"--config", config}, orderArgs(stated...)...)...); got.code != 2 || len(api.paths) != 0 {
		t.Fatalf("profile: code %d, calls %v:\n%s", got.code, api.paths, got.stderr)
	}
}

// The order exists when only printing it failed: that is not a failed order.
func TestOrderThatCannotBePrinted(t *testing.T) {
	api := orderAPI()
	api.stdout = brokenWriter{}
	got := runSales(t, api, false, "", orderArgs(append([]string{"--idempotency-key", testKey}, stated...)...)...)
	if got.code != 6 || len(api.placed) != 1 {
		t.Fatalf("code %d, %d placed:\n%s", got.code, len(api.placed), got.stderr)
	}
	requireText(t, "stderr", got.stderr, "the order was placed as bare-metal-orders/order-of-web-1", "--idempotency-key "+testKey)
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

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

// What changes between the preview and the order is refused by the server, with the exit code that
// docs/SCRIPTING.md gives for it.
func TestOrderRefusedByTheServerIsNotUnknown(t *testing.T) {
	for _, tc := range []struct {
		code   connect.Code
		reason string
		exit   int
	}{
		{connect.CodeFailedPrecondition, "OFFER_CHANGED", 2},
		{connect.CodeResourceExhausted, "SOLD_OUT", 1},
		{connect.CodeResourceExhausted, "QUOTA_EXCEEDED", 1},
		{connect.CodeAlreadyExists, "ALREADY_EXISTS", 9},
	} {
		api := orderAPI()
		api.place = func() (*baremetalv1.BareMetalOrder, error) {
			return nil, apiError(t, tc.code, tc.reason, "It changed.", nil)
		}
		got := runSales(t, api, false, "", orderArgs(stated...)...)
		if got.code != tc.exit || strings.Contains(got.stderr, "do not know") {
			t.Fatalf("%s: code %d, want %d:\n%s", tc.reason, got.code, tc.exit, got.stderr)
		}
		requireText(t, "stderr", got.stderr, "It changed. ("+tc.reason+")")
	}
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

	// An attempt that never arrived is placed now, with its own key.
	api = orderAPI()
	if got = runSales(t, api, false, "", args...); got.code != 0 || len(api.placed) != 1 || api.placed[0].GetIdempotencyKey() != testKey {
		t.Fatalf("code %d, placed %v:\n%s", got.code, api.placed, got.stderr)
	}
}

// An order that only has the same server name is another order: reporting it as this one would tell a
// script that a server it asked for is coming.
func TestOrderWithTheNameOfAnotherOrder(t *testing.T) {
	const otherKey = "projects/main/ssh-keys/desk"
	args := orderArgs(append([]string{"--idempotency-key", testKey, "--payment", "wallet", "--po-number", "PO-7",
		"--part", "drives=960gb:2", "--part", "cpu=silver"}, stated...)...)
	parts := func(cpu string, drives int32) *baremetalv1.BareMetalBuild {
		return &baremetalv1.BareMetalBuild{Parts: []*baremetalv1.BareMetalBuildPart{{GroupKey: "cpu", OptionKey: cpu, Quantity: 1}, {GroupKey: "drives", OptionKey: "960gb", Quantity: drives}}}
	}
	network := func(mode baremetalv1.BareMetalNetworkMode) func(*baremetalv1.BareMetalOrder, *baremetalv1.BareMetalOrderLine) {
		return func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) {
			l.NetworkAttachment = &baremetalv1.BareMetalNetworkAttachment{Version: 1, Mode: mode}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*baremetalv1.BareMetalOrder, *baremetalv1.BareMetalOrderLine)
		want   string // the difference named, or "" when it is this order
	}{
		{"the same order", func(*baremetalv1.BareMetalOrder, *baremetalv1.BareMetalOrderLine) {}, ""},
		{"project", func(o *baremetalv1.BareMetalOrder, _ *baremetalv1.BareMetalOrderLine) {
			o.ProjectName = "organizations/acme/projects/other"
		}, "Project: organizations/acme/projects/other, not " + testProject},
		{"server", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) {
			l.SkuName = "bare-metal-skus/example-2"
		}, "Server: example-2, not example-1"},
		{"term", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.TermMonths = 1 }, "Contract: month to month, not 12 months"},
		{"addresses", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.PublicIpv4PrefixLen = 29 }, "Public IPv4 block: /29, not /32"},
		{"part", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.Build = parts("gold", 2) }, "Parts: cpu=gold:1, drives=960gb:2, not cpu=silver:1, drives=960gb:2"},
		{"number of a part", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.Build = parts("silver", 4) }, "drives=960gb:4, not"},
		{"the public network, stated", network(baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_PUBLIC_ONLY), ""},
		{"a private network too", network(baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_DUAL), "Network: public and private, not public only"},
		{"only a private network", network(baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_PRIVATE_ONLY), "Network: private only, not public only"},
		{"a network this version does not know", network(9), "Network: 9, not public only"},
		{"operating system", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.Server.OsImage = "debian-12" }, "Operating system: debian-12, not ubuntu-26-04"},
		{"hostname", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.Server.Hostname = "db" }, "Hostname: db, not none"},
		{"login user", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.Server.LinuxUsername = "ops" }, "Login user: ops, not ubuntu"},
		{"SSH key", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) {
			l.Server.SshKeyNames = []string{otherKey}
		}, "SSH keys: " + otherKey + ", not " + testSSHKey},
		{"setup script", func(_ *baremetalv1.BareMetalOrder, l *baremetalv1.BareMetalOrderLine) { l.Server.UserDataSet = true }, "Setup script: given, not none"},
		{"purchase order", func(o *baremetalv1.BareMetalOrder, _ *baremetalv1.BareMetalOrderLine) { o.PoNumber = "PO-6" }, "Purchase order: PO-6, not PO-7"},
		{"payment", func(o *baremetalv1.BareMetalOrder, _ *baremetalv1.BareMetalOrderLine) {
			o.CollectionMethod = baremetalv1.CollectionMethod_COLLECTION_METHOD_INVOICE
		}, "Payment: INVOICE, not WALLET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := orderAPI()
			order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)
			order.PoNumber, order.Lines[0].Build = "PO-7", parts("silver", 2)
			tc.change(order, order.Lines[0])
			api.orders = []*baremetalv1.BareMetalOrder{order}
			got := runSales(t, api, false, "", args...)
			if len(api.placed) != 0 {
				t.Fatalf("placed %v", api.placed)
			}
			if tc.want == "" {
				if got.code != 0 {
					t.Fatalf("code %d:\n%s", got.code, got.stderr)
				}
				requireText(t, "stdout", got.stdout, order.GetName())
				return
			}
			if got.code != 2 || got.stdout != "" {
				t.Fatalf("code %d, stdout %q:\n%s", got.code, got.stdout, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "nothing was ordered", order.GetName(), tc.want, "choose another name")
			if n := strings.Count(got.stderr, ", not "); n != 1 {
				t.Fatalf("%d differences named:\n%s", n, got.stderr)
			}
		})
	}
}

// A saved price names the order that was placed with it, which settles whether a found one is it.
func TestOrderAtASavedPriceWithAnEarlierKey(t *testing.T) {
	args := append([]string{"order", "web-1", "--project", testProject, "--saved-price", "saved-1", "--accept-terms", "2026-01-01",
		"--ssh-key-name", testSSHKey, "--idempotency-key", testKey}, stated...)
	order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)
	// The saved price fixes the network too, so a private one is no difference.
	order.Lines[0].NetworkAttachment = &baremetalv1.BareMetalNetworkAttachment{Version: 1, Mode: baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_DUAL}
	for _, tc := range []struct {
		orderedAs string
		code      int
	}{{order.GetName(), 0}, {"", 2}, {"bare-metal-orders/another", 2}} {
		api := orderAPI()
		api.orders = []*baremetalv1.BareMetalOrder{order}
		api.savedPrice = &baremetalv1.BareMetalBuildQuote{Name: "bare-metal-build-quotes/saved-1", OrderName: tc.orderedAs}
		got := runSales(t, api, false, "", args...)
		if got.code != tc.code || len(api.placed) != 0 || api.readPrice.GetName() != "bare-metal-build-quotes/saved-1" {
			t.Fatalf("ordered as %q: code %d, placed %v, read %v:\n%s", tc.orderedAs, got.code, api.placed, api.readPrice, got.stderr)
		}
		if tc.code == 0 {
			requireText(t, "stdout", got.stdout, order.GetName())
		} else {
			requireText(t, "stderr", got.stderr, "nothing was ordered", "Price: not the saved price saved-1")
		}
	}
}

// A project named without its organization is looked up to learn whose orders to search.
func TestOrderWithAnEarlierKeyInAShortProjectName(t *testing.T) {
	api := orderAPI()
	api.project = &projectv1.Project{Name: "projects/main", Parent: "organizations/acme"}
	order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)
	order.ProjectName = "projects/main"
	api.orders = []*baremetalv1.BareMetalOrder{order}
	args := append([]string{"order", "web-1", "--project", "projects/main", "--sku", "example-1", "--term", "12", "--accept-terms", "2026-01-01",
		"--ssh-key-name", testSSHKey, "--idempotency-key", testKey}, stated...)
	got := runSales(t, api, false, "", args...)
	if got.code != 0 || len(api.placed) != 0 || api.listed[0].GetOrganizationName() != "organizations/acme" {
		t.Fatalf("code %d, placed %v, listed %v:\n%s", got.code, api.placed, api.listed, got.stderr)
	}
	requireText(t, "stdout", got.stdout, order.GetName())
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

// The help is where people take image ids and flags from, so what it names has to exist.
func TestBareMetalHelpNamesWhatExists(t *testing.T) {
	api := &salesAPI{}
	help := runSales(t, api, false, "", "--help").stdout
	requireText(t, "help", help, "--os-image ubuntu-24-04", "--ssh-key-name")
	order := runSales(t, api, false, "", "order", "--help").stdout
	requireText(t, "order help", order, "--os-image ubuntu-24-04", "like debian-12 for Debian 12", "An order needs\nan SSH key or a setup script")
	requireText(t, "cancel help", runSales(t, api, false, "", "orders", "cancel", "--help").stdout, "What you paid in advance for it goes back to your wallet.", "A confirmed order is not cancelled here.")
	requireText(t, "end help", runSales(t, api, false, "", "contract", "end", "--help").stdout,
		"--yes alone ends nothing", "contract end web-1 --now --yes --acknowledge-amount-minor AMOUNT_CENTS")
	// A server built to order is sold for 12 months or longer.
	if preview := runSales(t, api, false, "", "preview", "--help").stdout; !strings.Contains(preview, "--term 12 --part GROUP=CHOICE") || strings.Contains(preview, "--term 1 ") {
		t.Fatalf("preview help:\n%s", preview)
	}
	for line := range strings.Lines(runSales(t, api, false, "", "reinstall", "--help").stdout) {
		if strings.Contains(line, "--custom-image-url string") {
			requireText(t, "reinstall help", line, notForCatalogServers)
			return
		}
	}
	t.Fatal("reinstall has no --custom-image-url")
}

// These flags still have a way, or never had one: the advice says which.
func TestRemovedOrderFlagsSayWhatToDo(t *testing.T) {
	for flag, want := range map[string]string{
		"--user-data=#cloud-config":                   "pass --user-data-file",
		"--custom-image-url=https://example.com/x.gz": "--custom-image-url is not available for servers ordered from the catalog",
		"--label=a=b":      "--label is not available for servers ordered from the catalog",
		"--annotation=a=b": "--annotation is not available for servers ordered from the catalog",
	} {
		api := orderAPI()
		got := runSales(t, api, true, "y\n", orderArgs(flag)...)
		if got.code != 2 || len(api.paths) != 0 {
			t.Fatalf("%s: code %d, calls %v", flag, got.code, api.paths)
		}
		requireText(t, flag, got.stderr, want)
		if strings.Contains(got.stderr, "catalog list") {
			t.Fatalf("%s sends a customer who has a server chosen back to the catalog:\n%s", flag, got.stderr)
		}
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

// The server's own words for an order without its parts do not say how they are chosen here.
func TestMissingPartsNamesTheFlag(t *testing.T) {
	refusal := apiError(t, connect.CodeInvalidArgument, "INVALID_ARGUMENT", "Choose the parts of the server.", map[string]string{"field": "build_selections", "request_id": "req-1"})
	for name, args := range map[string][]string{
		"preview": {"preview", "--project", testProject, "--sku", "example-1", "--term", "12"},
		"order":   orderArgs(),
	} {
		api := orderAPI()
		api.refusal = refusal
		got := runSales(t, api, false, "", args...)
		if got.code != 2 || len(api.placed) != 0 {
			t.Fatalf("%s: code %d, placed %v", name, got.code, api.placed)
		}
		requireText(t, name, got.stderr, "Choose the parts of the server. (INVALID_ARGUMENT)", "`metalhost baremetal catalog parts example-1`", "--part GROUP=CHOICE", "Request ID: req-1")
	}

	// Someone who chose parts knows the flag, and a server without parts must not be told to use it.
	api := orderAPI()
	api.refusal = refusal
	got := runSales(t, api, false, "", "preview", "--project", testProject, "--sku", "example-1", "--term", "12", "--part", "cpu=silver")
	if got.code != 2 || strings.Contains(got.stderr, "--part") {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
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
	if api.skusAsked.GetGpuOnly() || strings.Contains(got.stdout, "--page-token") {
		t.Fatalf("asked %v:\n%s", api.skusAsked, got.stdout)
	}
	api.skusNext = "more"
	got = runSales(t, api, false, "", "catalog", "list", "--gpu")
	if !api.skusAsked.GetGpuOnly() {
		t.Fatalf("--gpu asked %v", api.skusAsked)
	}
	requireText(t, "a page that is not the last", got.stdout, "--page-token more")
	api.skusNext = ""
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
	// The amount is what the order asks for in advance, paid or not.
	requireText(t, "list", got.stdout, "SERVER", "IN ADVANCE", "web-1", "db-1", "ORD-web-1", "CONFIRMED", "deliver servers", "$450.00", "$900.00")
	if r := api.listed[0]; r.GetOrganizationName() != "organizations/acme" || !r.GetOpenOnly() || r.GetProjectName() != "" {
		t.Fatalf("listed %v", r)
	}
	api.listed = nil
	runSales(t, api, false, "", "orders", "list", "--org", "elsewhere", "--project", testProject)
	if r := api.listed[0]; r.GetOrganizationName() != "organizations/acme" || r.GetProjectName() != testProject {
		t.Fatalf("listed %v", r)
	}
	api.orders[0].State = baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY
	if got = runSales(t, api, true, "n\n", "orders", "cancel", "o-1"); got.code != 1 || api.cancelled != nil {
		t.Fatalf("code %d, cancelled %v", got.code, api.cancelled)
	}
	requireText(t, "stderr", got.stderr, "$900.00 before tax. What you paid of it goes back to your wallet.")
	api.orders[0].AgreementPolicyVersion = "policy-1"
	if got = runSales(t, api, false, "", "orders", "cancel", "o-1", "--yes"); got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "$900.00 before tax. What you paid of it goes back to your wallet.")
	if c := api.cancelled; c.GetName() != "bare-metal-orders/o-1" || c.GetExpectedVersion() != 4 || c.GetIdempotencyKey() == "" {
		t.Fatalf("cancelled %v", c)
	}
}

func TestOrdersCancelWithoutAnAnswerSaysWhereToLook(t *testing.T) {
	order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)
	order.State = baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY
	api := &salesAPI{orders: []*baremetalv1.BareMetalOrder{order}, cancelErr: connect.NewError(connect.CodeUnavailable, errors.New("busy"))}
	got := runSales(t, api, false, "", "orders", "cancel", "o-1", "--yes")
	if got.code != 6 || api.cancelled == nil {
		t.Fatalf("code %d, cancelled %v", got.code, api.cancelled)
	}
	requireText(t, "stderr", got.stderr, "we do not know whether the order was cancelled", "metalhost baremetal orders get")
}

// A confirmed order cannot be cancelled, so nobody is asked whether to; a late server can be, with a
// command of its own.
func TestOrdersCancelOfAConfirmedOrder(t *testing.T) {
	const lateFrom = 1800057600 // 2027-01-16 00:00 UTC
	for _, tc := range []struct {
		name  string
		state baremetalv1.OrderLineState
		from  int64
		want  string
	}{
		{"on its way", baremetalv1.OrderLineState_ORDER_LINE_STATE_WAITING_FOR_HOST, lateFrom,
			"`metalhost baremetal orders cancel-server order-of-web-1 SERVER`:\n  - web-1, with a full refund from 2027-01-16 (00:00 UTC), if it has not been delivered by then"},
		{"not cancellable when late", baremetalv1.OrderLineState_ORDER_LINE_STATE_WAITING_FOR_HOST, 0, "Contact support if you need help with it"},
		{"delivered", baremetalv1.OrderLineState_ORDER_LINE_STATE_RUNNING, lateFrom, "Contact support if you need help with it"},
		{"being installed", baremetalv1.OrderLineState_ORDER_LINE_STATE_INSTALLING, lateFrom, "Contact support if you need help with it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &salesAPI{orders: []*baremetalv1.BareMetalOrder{testOrder("web-1", tc.state)}}
			api.orders[0].Lines[0].CancelAllowedFromUnix = tc.from
			got := runSales(t, api, true, "y\n", "orders", "cancel", "order-of-web-1")
			if got.code != 2 || api.cancelled != nil || strings.Contains(got.stderr, "[y/N]") || strings.Contains(got.stderr, "advance payment") {
				t.Fatalf("code %d, cancelled %v:\n%s", got.code, api.cancelled, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "order ORD-web-1 is confirmed", tc.want)
		})
	}
}

// An order that is over has nothing to cancel, and nobody is told that money comes back for it.
func TestOrdersCancelOfAFinishedOrder(t *testing.T) {
	for _, state := range []baremetalv1.OrderState{baremetalv1.OrderState_ORDER_STATE_COMPLETED, baremetalv1.OrderState_ORDER_STATE_CANCELLED,
		baremetalv1.OrderState_ORDER_STATE_DECLINED, baremetalv1.OrderState_ORDER_STATE_EXPIRED} {
		order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_ENDED)
		order.State = state
		api := &salesAPI{orders: []*baremetalv1.BareMetalOrder{order}}
		got := runSales(t, api, true, "y\n", "orders", "cancel", "o-1")
		if got.code != 2 || api.cancelled != nil || strings.Contains(got.stderr, "[y/N]") || strings.Contains(got.stderr, "wallet") {
			t.Fatalf("%s: code %d, cancelled %v:\n%s", state, got.code, api.cancelled, got.stderr)
		}
		requireText(t, "stderr", got.stderr, "order ORD-web-1 is already "+strings.ToLower(strings.TrimPrefix(state.String(), "ORDER_STATE_")))
	}
}

// lateOrder is a confirmed order for two servers, of which db-1 can be cancelled from the given time.
func lateOrder(state baremetalv1.OrderLineState, from time.Time) *salesAPI {
	order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_RUNNING)
	late := testOrder("db-1", state).Lines[0]
	late.Id, late.Version, late.PrepaymentMinor, late.CancelAllowedFromUnix = "line-2", 7, 30000, from.Unix()
	order.Lines = append(order.Lines, late)
	return &salesAPI{orders: []*baremetalv1.BareMetalOrder{order}}
}

func TestOrdersCancelServer(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	api := lateOrder(baremetalv1.OrderLineState_ORDER_LINE_STATE_WAITING_FOR_HOST, past)
	got := runSales(t, api, true, "n\n", "orders", "cancel-server", "o-1", "db-1")
	if got.code != 1 || len(api.cancelledServers) != 0 {
		t.Fatalf("declined: code %d, cancelled %v", got.code, api.cancelledServers)
	}
	requireText(t, "stderr", got.stderr, "The advance payment for db-1 is $300.00 before tax. What you paid of it goes back to your wallet.", "Cancel db-1 of order ORD-web-1?")
	if got = runSales(t, api, false, "", "orders", "cancel-server", "o-1", "db-1"); got.code != 1 || len(api.cancelledServers) != 0 {
		t.Fatalf("nobody answers: code %d, cancelled %v", got.code, api.cancelledServers)
	}
	if got = runSales(t, api, false, "", "orders", "cancel-server", "o-1", "db-1", "--yes"); got.code != 0 || len(api.cancelledServers) != 1 {
		t.Fatalf("code %d, cancelled %v:\n%s", got.code, api.cancelledServers, got.stderr)
	}
	want := &baremetalv1.CancelDelayedBareMetalServerRequest{OrderName: "bare-metal-orders/o-1", LineId: "line-2", ExpectedVersion: 7, IdempotencyKey: api.cancelledServers[0].GetIdempotencyKey()}
	if !proto.Equal(api.cancelledServers[0], want) || want.IdempotencyKey == "" {
		t.Fatalf("sent %v\nwant %v", api.cancelledServers[0], want)
	}
	requireText(t, "stdout", got.stdout, "bare-metal-orders/order-of-web-1")
}

func TestOrdersCancelServerWithoutAnAnswerSaysWhereToLook(t *testing.T) {
	api := lateOrder(baremetalv1.OrderLineState_ORDER_LINE_STATE_TESTING, time.Now().Add(-time.Hour))
	api.cancelErr = connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	got := runSales(t, api, false, "", "orders", "cancel-server", "o-1", "db-1", "--yes")
	if got.code != 6 {
		t.Fatalf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "we do not know whether db-1 was cancelled", "`metalhost baremetal orders get o-1`")
}

// What cannot be cancelled is refused before anything is asked, with the reason.
func TestOrdersCancelServerThatCannotBeCancelled(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(48*time.Hour).UTC().Truncate(24*time.Hour)
	const waiting, installing = baremetalv1.OrderLineState_ORDER_LINE_STATE_WAITING_FOR_HOST, baremetalv1.OrderLineState_ORDER_LINE_STATE_INSTALLING
	unconfirmed := lateOrder(waiting, past)
	unconfirmed.orders[0].State = baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY
	for name, tc := range map[string]struct {
		api          *salesAPI
		server, want string
	}{
		"not late yet":         {lateOrder(waiting, future), "db-1", "db-1 can be cancelled from " + future.Format(time.DateOnly) + " (00:00 UTC)"},
		"being installed":      {lateOrder(installing, past), "db-1", "db-1 is in state INSTALLING and cannot be cancelled now"},
		"never for being late": {lateOrder(waiting, time.Unix(0, 0)), "db-1", "cannot be cancelled now"},
		"delivered":            {lateOrder(waiting, past), "web-1", "web-1 is in state RUNNING"},
		"not of this order":    {lateOrder(waiting, past), "typo", "order ORD-web-1 has no server typo. It is for web-1, db-1"},
		"order not confirmed":  {unconfirmed, "db-1", "`metalhost baremetal orders cancel order-of-web-1`"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runSales(t, tc.api, true, "y\n", "orders", "cancel-server", "o-1", tc.server)
			if got.code != 2 || len(tc.api.cancelledServers) != 0 || strings.Contains(got.stderr, "[y/N]") {
				t.Fatalf("code %d, cancelled %v:\n%s", got.code, tc.api.cancelledServers, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "nothing was cancelled", tc.want)
		})
	}
}

// A server that is installed and waits for a check of its network keeps the state INSTALLING, and can
// be cancelled when it is late.
func TestOrdersCancelServerThatWaitsForItsNetworkCheck(t *testing.T) {
	api := lateOrder(baremetalv1.OrderLineState_ORDER_LINE_STATE_INSTALLING, time.Now().Add(-time.Hour))
	api.orders[0].Lines[1].AwaitingNetworkCheck = true
	requireText(t, "stderr", runSales(t, api, true, "", "orders", "cancel", "o-1").stderr, "cancel-server order-of-web-1 SERVER`:\n  - db-1, with a full refund from ")
	if got := runSales(t, api, false, "", "orders", "cancel-server", "o-1", "db-1", "--yes"); got.code != 0 || len(api.cancelledServers) != 1 {
		t.Fatalf("code %d, cancelled %v:\n%s", got.code, api.cancelledServers, got.stderr)
	}
}

func unpaidOrder() *baremetalv1.BareMetalOrder {
	order := testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)
	order.State, order.PrepaymentWaitingForFunds = baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY, true
	order.NextAction, order.StateDeadlineUnix = baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_FUND_WALLET, 1800091800 // 2027-01-16 09:30 UTC
	return order
}

// The API answers a payment that it could not take with the order as it is. The command fails then,
// so that a script does not go on as if it were paid, and still prints the order.
func TestOrdersPayThatPaidNothingFails(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*baremetalv1.BareMetalOrder)
		want   []string
	}{
		"too little in the wallet": {func(*baremetalv1.BareMetalOrder) {}, []string{"the wallet has too little for its advance payment of $900.00 before tax", "Add funds",
			"`metalhost baremetal orders pay order-of-web-1` before 2027-01-16 09:30 UTC, when the order expires", "Promotional credit cannot pay for servers"}},
		"due by invoice": {func(o *baremetalv1.BareMetalOrder) {
			o.PrepaymentWaitingForFunds, o.NextAction, o.PrepaymentInvoiceName = false, baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_PAY_INVOICE, "invoices/i-1"
		}, []string{"due by invoice", "`metalhost baremetal invoices get i-1`"}},
		"on its way": {func(o *baremetalv1.BareMetalOrder) {
			o.PrepaymentWaitingForFunds, o.NextAction = false, baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_PROCESS_PAYMENT
		}, []string{"its payment is not finished yet", "`metalhost baremetal orders get order-of-web-1`"}},
	} {
		t.Run(name, func(t *testing.T) {
			order := unpaidOrder()
			tc.change(order)
			got := runSales(t, &salesAPI{orders: []*baremetalv1.BareMetalOrder{order}}, false, "", "orders", "pay", "o-1", "--yes", "-o", "json")
			if got.code != 1 {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "stdout", got.stdout, "bare-metal-orders/order-of-web-1")
			requireText(t, "stderr", got.stderr, append(tc.want, "the order is not paid: ")...)
		})
	}
}

// An order whose advance payment could not be taken is placed all the same, but it ends unless it is
// paid in time.
func TestOrderThatIsNotPaidSaysWhatToFund(t *testing.T) {
	api := orderAPI()
	api.place = func() (*baremetalv1.BareMetalOrder, error) { return unpaidOrder(), nil }
	got := runSales(t, api, false, "", orderArgs(stated...)...)
	if got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "The order is placed, but the wallet has too little for its advance payment of $900.00 before tax.", "`metalhost baremetal orders pay order-of-web-1` before 2027-01-16 09:30 UTC")
	if paid := runSales(t, orderAPI(), false, "", orderArgs(stated...)...); strings.Contains(paid.stderr, "The order is placed, but") {
		t.Fatalf("an order that is paid:\n%s", paid.stderr)
	}
}

func TestOrdersPay(t *testing.T) {
	api := &salesAPI{orders: []*baremetalv1.BareMetalOrder{testOrder("web-1", baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD)}}
	got := runSales(t, api, false, "", "orders", "pay", "o-1")
	if got.code != 0 || api.retried.GetName() != "bare-metal-orders/o-1" {
		t.Fatalf("code %d, retried %v:\n%s", got.code, api.retried, got.stderr)
	}
	requireText(t, "stdout", got.stdout, "bare-metal-orders/order-of-web-1")
}

// It takes money, so it says how much and asks.
func TestOrdersPayAsks(t *testing.T) {
	for _, terminal := range []bool{true, false} {
		api := &salesAPI{orders: []*baremetalv1.BareMetalOrder{unpaidOrder()}}
		got := runSales(t, api, terminal, "n\n", "orders", "pay", "o-1")
		if got.code != 1 || api.retried != nil {
			t.Fatalf("terminal %t: code %d, retried %v", terminal, got.code, api.retried)
		}
		requireText(t, "stderr", got.stderr, "$900.00 before tax", "Pay it now?", "nothing was changed")
	}
}

func TestSavedPricesDelete(t *testing.T) {
	api := &salesAPI{}
	if got := runSales(t, api, true, "n\n", "saved-prices", "delete", "saved-1"); got.code != 1 || len(api.paths) != 0 {
		t.Fatalf("declined: code %d, calls %v", got.code, api.paths)
	}
	got := runSales(t, api, true, "y\n", "saved-prices", "delete", "saved-1")
	if got.code != 0 || api.deleted.GetName() != "bare-metal-build-quotes/saved-1" {
		t.Fatalf("code %d, deleted %v:\n%s", got.code, api.deleted, got.stderr)
	}
}

func TestSavedPricesList(t *testing.T) {
	price := func(name, order string, valid time.Duration) *baremetalv1.BareMetalBuildQuote {
		return &baremetalv1.BareMetalBuildQuote{Name: "bare-metal-build-quotes/" + name, Reference: "QUO-" + name, SkuDisplayName: "Example One", TermMonths: 12, OrderName: order,
			ValidUntilUnix: time.Now().Add(valid).Unix(), Price: &baremetalv1.BareMetalPriceBreakdown{MonthlyTotalMinor: 45000, Currency: "USD"}}
	}
	api := &salesAPI{savedPrices: []*baremetalv1.BareMetalBuildQuote{
		price("s-1", "", 49*time.Hour), price("s-2", "", -97*time.Hour), price("s-3", "bare-metal-orders/o-1", -97*time.Hour)}}
	list := []string{"saved-prices", "list", "--org", "acme", "--include-closed"}
	lines := strings.Split(runSales(t, api, false, "", list...).stdout, "\n")
	for i, want := range [][]string{{"STATE", "VALID UNTIL"}, {"s-1", "OPEN", "Example One", "12 months", "$450.00", "in 2d"}, {"s-2", "EXPIRED", "4d ago"}, {"s-3", "ORDERED", "o-1"}} {
		requireText(t, "list", lines[i], want...)
	}
	if got := runSales(t, api, false, "", append(list, "-q")...); !strings.HasPrefix(got.stdout, "bare-metal-build-quotes/s-1\n") {
		t.Fatalf("quiet list:\n%s", got.stdout)
	}
	api.savedPrices = nil
	if got := runSales(t, api, false, "", list...); got.stdout != "No saved prices found.\n" {
		t.Fatalf("an empty list: %q", got.stdout)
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
		{"owed, yes alone", true, "", 123400, []string{"--now", "--yes"}, 0, 2, "use --yes together with --acknowledge-amount-minor 123400"},
		{"owed, piped answer", false, "y\n", 123400, []string{"--now"}, 0, 2, "--acknowledge-amount-minor 123400"},
		{"owed, stated without yes", false, "", 123400, []string{"--now", "--acknowledge-amount-minor", "123400"}, 0, 1, "nothing was changed. To run this without the question, add --yes"},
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

// What the server says about an advance payment it keeps comes with its words about the data.
func TestContractEndSaysWhatHappensToAnAdvancePayment(t *testing.T) {
	api := contractAPI(0)
	api.endPreview.PrepaymentAppliedMinor, api.endPreview.PrepaymentRefundMinor = 45000, 1500
	api.endPreview.DataStatement = "Copy your data first. Metalhost retains the rest of the prepayment."
	got := runSales(t, api, true, "n\n", "contract", "end", "web-1", "--now")
	requireText(t, "stderr", got.stderr, "Advance payment used:     $450.00", "Refunded to your wallet:  $15.00 when the service ends",
		"What happens:             Copy your data first. Metalhost retains the rest of the prepayment.")
	requireText(t, "help", runSales(t, api, false, "", "contract", "end", "--help").stdout, "what happens to an advance payment and to the data")
}

// What of an advance payment is not refunded is money lost, so it has a line of its own and is in the
// question. With --yes it is shown, and the service is ended.
func TestContractEndStatesWhatIsNotRefunded(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		question string
	}{
		{nil, "End the service for web-1 on 2027-01-31 and give up $900.00 of the advance payment?"},
		{[]string{"--now"}, "End the service for web-1 now and give up $900.00 of the advance payment?"},
	} {
		api := contractAPI(0)
		api.endPreview.PrepaymentAppliedMinor, api.endPreview.PrepaymentRetainedMinor = 45000, 90000
		args := append([]string{"contract", "end", "web-1"}, tc.args...)
		got := runSales(t, api, true, "n\n", args...)
		requireText(t, "asked", got.stderr, "Advance payment not refunded:  $900.00", tc.question)
		if got.code != 1 || len(api.ended) != 0 {
			t.Fatalf("declined: code %d, ended %v", got.code, api.ended)
		}
		got = runSales(t, api, false, "", append(args, "--yes")...)
		requireText(t, "with --yes", got.stderr, "Advance payment not refunded:  $900.00")
		if got.code != 0 || len(api.ended) != 1 {
			t.Fatalf("with --yes: code %d, ended %v:\n%s", got.code, api.ended, got.stderr)
		}
	}
	if got := runSales(t, contractAPI(0), true, "n\n", "contract", "end", "web-1"); strings.Contains(got.stderr, "not refunded") || strings.Contains(got.stderr, "give up") {
		t.Fatalf("nothing is kept:\n%s", got.stderr)
	}
}

// Ending at once is always refused for a server that Metalhost manages, so nobody is sent there.
func TestContractEndOfAManagedServerDoesNotPointToNow(t *testing.T) {
	late := contractAPI(0)
	late.previewErr = apiError(t, connect.CodeFailedPrecondition, "NOTICE_PERIOD_PASSED", "Too late.", map[string]string{"next_end_date": "2028-12-31"})
	for name, api := range map[string]*salesAPI{"too late": late, "already ending": endingContract()} {
		api.contract.ProviderManaged = true
		got := runSales(t, api, true, "y\n", "contract", "end", "web-1")
		if got.code != 2 || strings.Contains(got.stderr, "--now") {
			t.Fatalf("%s: code %d:\n%s", name, got.code, got.stderr)
		}
		requireText(t, name, got.stderr, "Metalhost manages this server", "Contact support")
	}
}

func TestContractEndWithoutAnAnswerSaysWhereToLook(t *testing.T) {
	api := contractAPI(0)
	api.endErr = connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	got := runSales(t, api, false, "", "contract", "end", "web-1", "--yes")
	if got.code != 6 || len(api.ended) != 1 {
		t.Fatalf("code %d, ended %v", got.code, api.ended)
	}
	requireText(t, "stderr", got.stderr, "we do not know whether the service was ended", "`metalhost baremetal contract get bare-metal-commitments/c-1`")

	// Ended at once, the contract is no longer found by the server's name at all.
	api = contractAPI(0)
	api.endErr = connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	if got = runSales(t, api, false, "", "contract", "end", "web-1", "--now", "--yes"); got.code != 6 {
		t.Fatalf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "`metalhost baremetal contract get bare-metal-commitments/c-1`")
}

// Notice that comes too late says what follows and how to see the amount that ending now costs: the
// server's own words speak of an amount shown, and none is.
func TestContractEndAfterTheLastDayToGiveNotice(t *testing.T) {
	late := func(metadata map[string]string) error {
		return apiError(t, connect.CodeFailedPrecondition, "NOTICE_PERIOD_PASSED", "You can still end early for the amount shown.", metadata)
	}
	dated := late(map[string]string{"next_end_date": "2028-12-31", "request_id": "req-1"})
	for name, tc := range map[string]struct {
		preview, end error
		want         string
	}{
		"at the preview":       {dated, nil, "The next date it can end without an extra charge is 2028-12-31."},
		"while it is answered": {nil, dated, "The next date it can end without an extra charge is 2028-12-31."},
		"without a next date":  {late(map[string]string{"request_id": "req-1"}), nil, "(NOTICE_PERIOD_PASSED).\nTo see"},
	} {
		t.Run(name, func(t *testing.T) {
			api := contractAPI(0)
			api.contract.TermEndDate, api.previewErr, api.endErr = "2027-12-31", tc.preview, tc.end
			got := runSales(t, api, true, "y\n", "contract", "end", "web-1")
			if got.code != 2 {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "nothing was ended", "the contract of web-1 renews for 12 months on 2027-12-31 (NOTICE_PERIOD_PASSED)", tc.want,
				"`metalhost baremetal contract end web-1 --now`; it asks before it ends anything", "Request ID: req-1")
			if strings.Contains(got.stderr, "amount shown") {
				t.Fatalf("speaks of an amount that is not shown:\n%s", got.stderr)
			}
		})
	}
}

// A contract that already has its end takes no second notice; ending it at once is still possible.
func TestContractEndOfAContractThatIsEnding(t *testing.T) {
	api := endingContract()
	got := runSales(t, api, true, "y\n", "contract", "end", "web-1")
	if got.code != 2 || len(api.ended) != 0 || strings.Contains(got.stderr, "[y/N]") {
		t.Fatalf("code %d, ended %v:\n%s", got.code, api.ended, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "the contract of web-1 already ends on 2999-12-31", "`metalhost baremetal contract end web-1 --now`")
	if got = runSales(t, api, true, "y\n", "contract", "end", "web-1", "--now"); got.code != 0 || len(api.ended) != 1 {
		t.Fatalf("now: code %d, ended %v:\n%s", got.code, api.ended, got.stderr)
	}
}

// Only a running contract can be ended, and the state is known before anything is asked.
func TestContractEndOfAContractThatIsNotRunning(t *testing.T) {
	for state, lease := range map[baremetalv1.CommitmentState]string{
		baremetalv1.CommitmentState_COMMITMENT_STATE_NOT_STARTED: "bare-metal-instances/web-1",
		baremetalv1.CommitmentState_COMMITMENT_STATE_ENDED:       "bare-metal-instances/web-1",
		baremetalv1.CommitmentState_COMMITMENT_STATE_CANCELLED:   "",
	} {
		for _, extra := range [][]string{nil, {"--now", "--yes"}} {
			api := contractAPI(0)
			api.contract.State, api.contract.LeaseName = state, lease
			// By the name that the list shows.
			got := runSales(t, api, true, "y\n", append([]string{"contract", "end", "c-1"}, extra...)...)
			if got.code != 2 || len(api.ended) != 0 || strings.Contains(got.stderr, "[y/N]") {
				t.Fatalf("%s: code %d, ended %v:\n%s", state, got.code, api.ended, got.stderr)
			}
			title := "the contract of web-1"
			if lease == "" {
				title = "the contract bare-metal-commitments/c-1"
			}
			requireText(t, "stderr", got.stderr, "nothing was changed: "+title+" is in state "+strings.TrimPrefix(state.String(), "COMMITMENT_STATE_"))
		}
	}
	if got := runSales(t, contractAPI(0), true, "y\n", "contract", "end", "typo"); got.code != 5 {
		t.Fatalf("an unknown contract: code %d:\n%s", got.code, got.stderr)
	}
}

// endingContract is a contract its customer gave notice for: it ends on the day its term does.
func endingContract() *salesAPI {
	api := contractAPI(0)
	c := api.contract
	c.EndKind = baremetalv1.EndKind_END_KIND_AT_TERM_END
	c.State, c.MonthlyPriceMinor, c.Currency = baremetalv1.CommitmentState_COMMITMENT_STATE_ENDING, 45000, "USD"
	c.TermEndDate, c.EndEffectiveDate = "2999-12-31", "2999-12-31"
	return api
}

func TestContractKeep(t *testing.T) {
	api := endingContract()
	got := runSales(t, api, true, "n\n", "contract", "keep", "web-1")
	if got.code != 1 || api.kept != nil {
		t.Fatalf("declined: code %d, kept %v", got.code, api.kept)
	}
	requireText(t, "stderr", got.stderr, "$450.00 before tax", "2999-12-31", "continues month to month", "Keep web-1 at $450.00 a month before tax?")
	if got = runSales(t, api, false, "", "contract", "keep", "bare-metal-commitments/c-1", "--yes"); got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	if api.asked.GetName() != "bare-metal-commitments/c-1" || api.kept.GetCommitmentName() != "bare-metal-commitments/c-1" || api.kept.GetExpectedVersion() != 3 {
		t.Fatalf("asked %v, kept %v", api.asked, api.kept)
	}

	api = contractAPI(0)
	if got = runSales(t, api, true, "y\n", "contract", "keep", "web-1"); got.code != 2 || api.kept != nil {
		t.Fatalf("a contract that is not ending: code %d, kept %v", got.code, api.kept)
	}

	api = endingContract()
	api.keepErr = connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	if got = runSales(t, api, false, "", "contract", "keep", "web-1", "--yes"); got.code != 6 {
		t.Fatalf("no answer: code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "we do not know whether the end was taken back", "`metalhost baremetal contract get bare-metal-commitments/c-1`")
}

// Only an end that notice set can be taken back, so nobody is asked whether to keep a server that
// Metalhost ends.
func TestContractKeepOfAnEndSetByMetalhost(t *testing.T) {
	for kind, code := range map[baremetalv1.EndKind]int{
		baremetalv1.EndKind_END_KIND_AT_TERM_END: 0, baremetalv1.EndKind_END_KIND_MONTH_END: 0,
		baremetalv1.EndKind_END_KIND_EARLY: 2, baremetalv1.EndKind_END_KIND_NONPAYMENT: 2, baremetalv1.EndKind_END_KIND_ADMIN: 2,
	} {
		api := endingContract()
		api.contract.EndKind = kind
		got := runSales(t, api, true, "y\n", "contract", "keep", "web-1")
		if got.code != code || (api.kept != nil) != (code == 0) {
			t.Fatalf("%s: code %d, kept %v:\n%s", kind, got.code, api.kept, got.stderr)
		}
		if code == 0 {
			continue
		}
		requireText(t, "stderr", got.stderr, "ends on 2999-12-31", "was set by Metalhost", "Contact support")
		if strings.Contains(got.stderr, "If you keep it") || strings.Contains(got.stderr, "[y/N]") {
			t.Fatalf("%s: offers to keep it:\n%s", kind, got.stderr)
		}
	}
}

// Taking back the end of a contract that renews can commit to 12 more months: that is said, with the
// price, before the question.
func TestContractKeepSaysWhenItRenews(t *testing.T) {
	api := endingContract()
	api.contract.RenewalPolicy = baremetalv1.RenewalPolicy_RENEWAL_POLICY_RENEW_12_MONTHS
	api.contract.NoticeDeadlineDate = "2999-10-02"
	got := runSales(t, api, true, "n\n", "contract", "keep", "web-1")
	requireText(t, "stderr", got.stderr, "it renews for 12 months on 2999-12-31, unless you end it again by 2999-10-02", "Keep web-1 at $450.00 a month before tax?")

	api.contract.NoticeDeadlineDate = "2020-10-02"
	got = runSales(t, api, true, "n\n", "contract", "keep", "web-1")
	requireText(t, "stderr", got.stderr, "it renews for 12 months on 2999-12-31. The last day to give notice for that was 2020-10-02, so ending the new term early leaves what remains of it owed",
		"Keep web-1 at $450.00 a month before tax, for 12 more months from 2999-12-31?")
	if api.kept != nil {
		t.Fatalf("kept %v", api.kept)
	}
	// Notice still counts on the last day itself.
	if noticePassed(api.contract, "2020-10-02") || !noticePassed(api.contract, "2020-10-03") {
		t.Fatal("the last day to give notice is not the last")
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

func TestHandoverReport(t *testing.T) {
	api := &salesAPI{handover: &baremetalv1.BareMetalHandover{LeaseName: "bare-metal-instances/web-1"}}
	got := runSales(t, api, false, "", "handover", "report", "web-1", "--category", "not-reachable", "--description", "No answer on SSH")
	want := &baremetalv1.ReportBareMetalHandoverProblemRequest{LeaseName: "bare-metal-instances/web-1",
		Category: baremetalv1.HandoverProblemCategory_HANDOVER_PROBLEM_CATEGORY_NOT_REACHABLE, Description: "No answer on SSH"}
	if got.code != 0 || !proto.Equal(api.reported, want) {
		t.Fatalf("code %d, reported %v:\n%s", got.code, api.reported, got.stderr)
	}
	api = &salesAPI{}
	if got = runSales(t, api, false, "", "handover", "report", "web-1", "--category", "noise", "--description", "Loud"); got.code != 2 || len(api.paths) != 0 {
		t.Fatalf("an unknown category: code %d, calls %v", got.code, api.paths)
	}
}

func TestInvoicesList(t *testing.T) {
	api := &salesAPI{invoices: []*invoicingv1.Invoice{{Name: "invoices/i-1", Number: "INV-1", Status: invoicingv1.InvoiceStatus_INVOICE_STATUS_OPEN,
		TotalMinor: 45000, AmountDueMinor: 45000, DueDate: "2027-01-15", Currency: "USD"}}}
	got := runSales(t, api, false, "", "invoices", "list", "--org", "acme")
	requireText(t, "stdout", got.stdout, "INV-1", "i-1", "OPEN", "$450.00", "2027-01-15")
	if api.invoicesFor.GetUnpaidOnly() || api.invoicesFor.GetOrganizationName() != "organizations/acme" {
		t.Fatalf("asked %v", api.invoicesFor)
	}
	runSales(t, api, false, "", "invoices", "list", "--org", "acme", "--unpaid")
	if !api.invoicesFor.GetUnpaidOnly() {
		t.Fatalf("--unpaid asked %v", api.invoicesFor)
	}
}

// A server on a contract shows it as a word, not as the number of an unknown enum value.
// The API answers a release of an unknown server with success, so the CLI looks first.
func TestReinstallSendsWhatWasGiven(t *testing.T) {
	const name = "bare-metal-instances/web-1"
	script := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntrue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		args  []string
		want  *baremetalv1.ReinstallBareMetalRequest
		calls int
	}{
		{"as it is", nil, &baremetalv1.ReinstallBareMetalRequest{}, 1},
		// The server's project, not the active one, and it is read once.
		{"keys as they are listed", []string{"--project", "projects/other", "--ssh-key-name", "laptop", "--ssh-key-name", "desk"},
			&baremetalv1.ReinstallBareMetalRequest{SshKeyNames: []string{"projects/main/ssh-keys/laptop", "projects/main/ssh-keys/desk"}}, 2},
		{"a key by its whole name", []string{"--ssh-key-name", testSSHKey}, &baremetalv1.ReinstallBareMetalRequest{SshKeyNames: []string{testSSHKey}}, 1},
		{"a script as text", []string{"--user-data", "#cloud-config"}, &baremetalv1.ReinstallBareMetalRequest{UserData: "#cloud-config"}, 1},
		{"a script in a file", []string{"--user-data-file", script}, &baremetalv1.ReinstallBareMetalRequest{UserData: "#!/bin/sh\ntrue\n"}, 1},
		{"no script any more", []string{"--remove-user-data"}, &baremetalv1.ReinstallBareMetalRequest{RemoveUserData: true}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &salesAPI{instance: &baremetalv1.BareMetalInstance{Name: name, ProjectName: "projects/main"}}
			got := runSales(t, api, false, "", append([]string{"reinstall", "web-1", "--yes"}, tc.args...)...)
			if got.code != 0 || len(api.reinstalled) != 1 || len(api.paths) != tc.calls {
				t.Fatalf("code %d, calls %v:\n%s", got.code, api.paths, got.stderr)
			}
			tc.want.Name = name
			if !proto.Equal(api.reinstalled[0], tc.want) {
				t.Fatalf("sent %v\nwant %v", api.reinstalled[0], tc.want)
			}
		})
	}
}

// A reinstall wipes a disk, so what would leave the server with other keys or another script than the
// ones meant stops it.
func TestReinstallThatIsNotSent(t *testing.T) {
	blank := filepath.Join(t.TempDir(), "blank")
	if err := os.WriteFile(blank, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"an empty key", []string{"--ssh-key-name", " "}, 2, "--ssh-key-name was given an empty name"},
		{"an empty script", []string{"--user-data-file", blank}, 2, "nothing was changed: the setup script"},
		{"a file without a name", []string{"--user-data-file", ""}, 1, "no such file"},
		{"two scripts", []string{"--user-data", "x", "--user-data-file", blank}, 2, "none of the others can be"},
		{"a new script and none", []string{"--user-data", "x", "--remove-user-data"}, 2, "none of the others can be"},
		{"a key of an unknown server", []string{"--ssh-key-name", "laptop"}, 5, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &salesAPI{}
			got := runSales(t, api, false, "", append([]string{"reinstall", "web-1", "--yes"}, tc.args...)...)
			if got.code != tc.code || len(api.reinstalled) != 0 {
				t.Fatalf("code %d, sent %v:\n%s", got.code, api.reinstalled, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
		})
	}

	api := &salesAPI{}
	if got := runSales(t, api, true, "n\n", "reinstall", "web-1"); got.code != 1 || len(api.paths) != 0 {
		t.Fatalf("declined: code %d, calls %v", got.code, api.paths)
	}
}

func TestISODeleteAsksFirst(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		answer   string
		args     []string
		code     int
		want     string
	}{
		{"answered", true, "y\n", nil, 0, "Delete ISO isos/acme/one.iso"},
		{"declined", true, "n\n", nil, 1, "aborted; nothing was changed\n"},
		// Scripts were written before the question existed.
		{"nobody to answer", false, "", nil, 0, ""},
		{"from a script", false, "", []string{"--yes"}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &salesAPI{}
			got := runSales(t, api, tc.terminal, tc.answer, append([]string{"iso", "delete", "--project", testProject, "--object-key", "isos/acme/one.iso"}, tc.args...)...)
			if got.code != tc.code || len(api.paths) != 1-tc.code {
				t.Fatalf("code %d, calls %v:\n%s", got.code, api.paths, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
			if want := (&baremetalv1.DeleteBareMetalISORequest{ProjectName: testProject, ObjectKey: "isos/acme/one.iso"}); tc.code == 0 && !proto.Equal(api.deletedISOs[0], want) {
				t.Fatalf("sent %v", api.deletedISOs)
			}
		})
	}
}

// Switching off can be taken back with --action on, so like `vm stop` it does not ask. What cannot be
// taken back is what the server had not saved, and the help has to say that.
func TestPowerOffDoesNotAskAndSaysWhatItDoes(t *testing.T) {
	api := &salesAPI{}
	got := runSales(t, api, false, "", "power", "web-1", "--action", "off")
	if got.code != 0 || len(api.powered) != 1 || api.powered[0].GetAction() != baremetalv1.BareMetalPowerAction_BARE_METAL_POWER_ACTION_OFF {
		t.Fatalf("code %d, sent %v:\n%s", got.code, api.powered, got.stderr)
	}
	requireText(t, "help", runSales(t, api, false, "", "power", "--help").stdout,
		"cuts the power at once", "not written to its disks is lost", "sudo poweroff", "does not ask first", "off (cuts the power at once)")
}

func TestReleaseOfAnUnknownServer(t *testing.T) {
	api := &salesAPI{}
	got := runSales(t, api, true, "y\n", "release", "typo", "--yes")
	if got.code != 5 || len(api.released) != 0 || got.stdout != "" {
		t.Fatalf("code %d, released %v:\n%s", got.code, api.released, got.stdout)
	}
	requireText(t, "stderr", got.stderr, "nothing was released: the server bare-metal-instances/typo was not found")

	// One that exists when it is read is released, even if it is gone a moment later.
	api = &salesAPI{instance: &baremetalv1.BareMetalInstance{Name: "bare-metal-instances/web-1"}}
	if got = runSales(t, api, true, "n\n", "release", "web-1"); got.code != 1 || len(api.released) != 0 {
		t.Fatalf("declined: code %d, released %v", got.code, api.released)
	}
	got = runSales(t, api, true, "y\n", "release", "web-1")
	requireText(t, "question", got.stderr, "web-1 is switched off and the data on its disks is lost for good. Release it?")
	if got.code != 0 || got.stdout != "Released bare-metal-instances/web-1\n" || len(api.released) != 1 {
		t.Fatalf("code %d, released %v:\n%s%s", got.code, api.released, got.stdout, got.stderr)
	}
}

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
	quote := &baremetalv1.BareMetalQuote{Name: "bare-metal-quotes/q-1", OrganizationName: "organizations/acme", State: baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_SENT,
		Lines: []*baremetalv1.BareMetalQuoteLine{{LineNo: 1, SkuDisplayName: "Example One", Quantity: 2,
			Stock: &baremetalv1.BareMetalStockInfo{State: baremetalv1.StockState_STOCK_STATE_SOLD_AHEAD, EtaBusinessDays: 7}}}}
	const page = "https://app.example.test/o/acme/orders/quotes/q-1"
	api := &salesAPI{quote: quote, acceptance: &baremetalv1.PreviewBareMetalQuoteAcceptanceResponse{Quote: quote}}
	got := runSales(t, api, false, "", "quotes", "get", "q-1", "-o", "json")
	requireText(t, "stderr", got.stderr, "Accept it at "+page)
	if !strings.HasPrefix(got.stdout, "{") || strings.Contains(got.stdout, "Accept it") {
		t.Fatalf("stdout:\n%s", got.stdout)
	}
	requireText(t, "table", runSales(t, api, false, "", "quotes", "get", "q-1").stdout, "SOLD_AHEAD", "ETA_BUSINESS_DAYS")

	// A quote holds no servers, so an open one can still be refused. Its page shows the same.
	api.acceptance.Blockers = []*baremetalv1.BareMetalOrderBlocker{{Reason: "SOLD_OUT", Message: "Example One is sold out."}}
	got = runSales(t, api, false, "", "quotes", "get", "q-1")
	requireText(t, "stderr", got.stderr, "The quote cannot be accepted yet:\n  - Example One is sold out. (SOLD_OUT)", "Its page in the web app is "+page)
	if got.code != 0 || strings.Contains(got.stderr, "Accept it at") {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}

	// The quote is what was asked for, so a check that fails does not fail the command.
	api.acceptErr = connect.NewError(connect.CodeUnavailable, errors.New("connection lost"))
	got = runSales(t, api, false, "", "quotes", "get", "q-1")
	requireText(t, "stderr", got.stderr, "We could not check whether the quote can be accepted now (connection lost).", page)
	if got.code != 0 || strings.Contains(got.stderr, "Accept it at") {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}

	quote.State, api.acceptAsked = baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_EXPIRED, 0
	if got := runSales(t, api, false, "", "quotes", "get", "q-1"); got.stderr != "" || api.acceptAsked != 0 {
		t.Fatalf("an expired quote, asked %d times:\n%s", api.acceptAsked, got.stderr)
	}

	// The servers of one line can be available at different times.
	quote.State = baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_SENT
	quote.Lines[0].Quantity, quote.Lines[0].InStockQuantity, quote.Lines[0].LaterEtaBusinessDays, quote.Lines[0].UnavailableQuantity = 4, 1, 40, 1
	got = runSales(t, api, false, "", "quotes", "get", "q-1")
	requireText(t, "stderr", got.stderr, "Line 1, 4 of Example One: 1 in stock, 2 in about 40 business days, 1 cannot be ordered now")
	quote.Lines[0].InStockQuantity, quote.Lines[0].UnavailableQuantity = 4, 0
	if got = runSales(t, api, false, "", "quotes", "get", "q-1"); strings.Contains(got.stderr, "Line 1") {
		t.Fatalf("all in stock:\n%s", got.stderr)
	}

	quote.Lines[0].RemoteConsole = baremetalv1.RemoteConsole_REMOTE_CONSOLE_AVAILABLE
	quote.Lines = append(quote.Lines, &baremetalv1.BareMetalQuoteLine{LineNo: 2, SkuDisplayName: "Example Two", RemoteConsole: baremetalv1.RemoteConsole_REMOTE_CONSOLE_NONE})
	got = runSales(t, api, false, "", "quotes", "get", "q-1")
	requireText(t, "stderr", got.stderr, "Remote console of Example Two: none. If you can no longer sign in to the server, only a reinstall helps")
	if strings.Contains(got.stderr, "Remote console of Example One") {
		t.Fatalf("a server with a console:\n%s", got.stderr)
	}

	if got := appPage("https://api.example.com", "organizations/acme", "orders"); got != "https://app.example.com/o/acme/orders" {
		t.Fatalf("page %q", got)
	}
	if got := appPage("http://127.0.0.1:8080", "organizations/acme", "orders"); got != "" {
		t.Fatalf("an installation whose web app is not known: %q", got)
	}
}
