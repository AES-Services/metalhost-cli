package command

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/AES-Services/metalhost-cli/internal/output"
	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1"
	baremetalv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1/baremetalv1connect"
	projectv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1"
)

// Ordering a server from the catalog: what is for sale, what an order would cost, placing it, and
// following it. An order takes money and commits its organization to a term, so nothing here is
// sent twice and nothing is ordered at a price or under terms the caller did not state.

const (
	skuPrefix        = "bare-metal-skus/"
	serverPrefix     = "bare-metal-instances/"
	orderPrefix      = "bare-metal-orders/"
	quotePrefix      = "bare-metal-quotes/"
	savedPricePrefix = "bare-metal-build-quotes/"
	// addressPrefixLen is the public IPv4 block a server gets unless another is asked for: one
	// address.
	addressPrefixLen = 32
	// What a server is set up with when nothing else is asked for. Sent with the order, so that what
	// is shown is what is installed.
	defaultOSImage   = "ubuntu-26-04"
	defaultLoginUser = "ubuntu"
)

// withClient adapts a command body to cobra: it loads the profile and a service client first.
func withClient[C any](opts *rootOptions, newClient func(*commandContext) (C, error), run func(cmd *cobra.Command, args []string, cc *commandContext, client C) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		cc, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := newClient(cc)
		if err != nil {
			return err
		}
		return run(cmd, args, cc, client)
	}
}

// requireOrgName is requireOrg with a bare slug accepted.
func requireOrgName(cc *commandContext) (string, error) {
	org, err := requireOrg(cc, "")
	if err != nil {
		return "", err
	}
	return qualifyName(org, "organizations/"), nil
}

// projectOrganization is the organization a project belongs to. The profile's organization is only
// a default and can be another one.
func projectOrganization(cmd *cobra.Command, cc *commandContext, project string) (string, error) {
	if org, _, ok := strings.Cut(project, "/projects/"); ok && strings.HasPrefix(org, "organizations/") {
		return org, nil
	}
	client, err := cc.projectClient()
	if err != nil {
		return "", err
	}
	resp, err := client.GetProject(cmd.Context(), connect.NewRequest(&projectv1.GetProjectRequest{Name: project}))
	if err != nil {
		return "", err
	}
	return resp.Msg.GetProject().GetParent(), nil
}

// stdinIsTerminal reports whether a person can answer a question. A variable so tests can stand in
// for one.
var stdinIsTerminal = func(cmd *cobra.Command) bool {
	f, ok := cmd.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// confirm asks a yes/no question unless --yes answered it. Anything but yes stops the command.
func confirm(cmd *cobra.Command, yes bool, question string) error {
	if yes {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(newPromptReader(cmd).readLine(question + " [y/N]: "))) {
	case "y", "yes":
		return nil
	}
	return aborted(cmd)
}

// aborted stops a command whose question was not answered with yes. Where nobody can answer, it says
// how to run the command without the question.
func aborted(cmd *cobra.Command) error {
	message := "aborted; nothing was changed"
	if !stdinIsTerminal(cmd) {
		message += ". To run this without the question, add --yes"
	}
	return &exitError{code: exitGeneric, message: message}
}

// --- Catalog ------------------------------------------------------------------------------

func bmCatalogCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "catalog", Short: "Servers for sale: configurations, prices, availability and parts"}

	var pages pageFlags
	var dc string
	var gpu bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List the servers for sale",
		RunE: withClient(opts, (*commandContext).bareMetalCatalogClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client baremetalv1connect.BareMetalCatalogServiceClient) error {
			page, err := invokeList(cmd, client.ListBareMetalSkus, &baremetalv1.ListBareMetalSkusRequest{
				DatacenterName: qualifyName(dc, "datacenters/"), GpuOnly: gpu,
				PageSize: effectivePageSize(pages), PageToken: pages.pageToken,
			}, pages.all)
			if err != nil {
				return err
			}
			var rows [][]string
			for _, sku := range page.(*baremetalv1.ListBareMetalSkusResponse).GetSkus() {
				rows = append(rows, []string{
					lastSegment(sku.GetName()), sku.GetDisplayName(), skuLocation(sku), gpuText(sku), stockText(sku.GetStock()), lowestPrice(sku),
				})
			}
			return cc.writeRows(page, []string{"SKU", "SERVER", "LOCATION", "GPU", "DELIVERY", "MONTHLY FROM"}, rows)
		}),
	}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&dc, "datacenter", "", "only servers in this datacenter, e.g. us-dal-1")
	list.Flags().BoolVar(&gpu, "gpu", false, "only servers with GPUs")

	get := &cobra.Command{
		Use:   "get SKU",
		Short: "Show one server and its price for each contract length",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalCatalogClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalCatalogServiceClient) error {
			resp, err := invoke(cmd, client.GetBareMetalSku, &baremetalv1.GetBareMetalSkuRequest{Name: qualifyName(args[0], skuPrefix)})
			if err != nil {
				return err
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}

	var months int32
	parts := &cobra.Command{
		Use:   "parts SKU",
		Short: "Show the parts of a server built to order, with their monthly prices",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalCatalogClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalCatalogServiceClient) error {
			resp, err := invoke(cmd, client.GetBareMetalConfigurator, &baremetalv1.GetBareMetalConfiguratorRequest{SkuName: qualifyName(args[0], skuPrefix)})
			if err != nil {
				return err
			}
			c := resp.(*baremetalv1.GetBareMetalConfiguratorResponse).GetConfigurator()
			terms := offeredTerms(c.GetSku())
			if months == 0 && len(terms) > 0 {
				months = terms[0]
			}
			var rows [][]string
			for _, g := range c.GetGroups() {
				for _, o := range g.GetOptions() {
					price, ok := partPrice(o, months)
					if !ok {
						return refuse("this server is not offered for %s; it is offered for %s", termText(months), termsText(terms))
					}
					rows = append(rows, []string{
						g.GetKey() + "=" + o.GetKey(), o.GetLabel(), chooseText(g), strconv.Itoa(int(o.GetDefaultQuantity())), price, requiresText(o),
					})
				}
			}
			if err := cc.writeRows(resp, []string{"PART", "WHAT IT IS", "CHOOSE", "STANDARD", "MONTHLY EACH", "ONLY WITH"}, rows); err != nil {
				return err
			}
			if cc.tableFormat() {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nPrices are for %s, before tax. Choose with --part GROUP=CHOICE, or --part GROUP=CHOICE:QUANTITY.\n", termText(months))
			}
			return nil
		}),
	}
	parts.Flags().Int32Var(&months, "term", 0, "contract length in months to price the parts for (defaults to the shortest offered)")

	cmd.AddCommand(list, get, parts)
	return cmd
}

func lastSegment(name string) string { return name[strings.LastIndexByte(name, '/')+1:] }

func skuLocation(sku *baremetalv1.BareMetalSku) string {
	if name := strings.TrimSpace(sku.GetDatacenterDisplayName()); name != "" {
		return name
	}
	return lastSegment(sku.GetDatacenterName())
}

func gpuText(sku *baremetalv1.BareMetalSku) string {
	if sku.GetGpuCount() == 0 {
		return "-"
	}
	return fmt.Sprintf("%dx %s", sku.GetGpuCount(), sku.GetGpuModel())
}

// lowestPrice is the cheapest monthly price offered, with one public IPv4 address where the
// catalog states it, and the contract length it is for.
func lowestPrice(sku *baremetalv1.BareMetalSku) string {
	best := ""
	var lowest int64
	for _, o := range sku.GetOffers() {
		monthly := o.GetMonthlyPriceMinor()
		if o.DefaultMonthlyTotalMinor != nil {
			monthly = o.GetDefaultMonthlyTotalMinor()
		}
		if best == "" || monthly < lowest {
			lowest = monthly
			best = fmt.Sprintf("%s (%s)", output.Money(monthly, o.GetCurrency()), termText(o.GetTermMonths()))
		}
	}
	if best == "" {
		return "-"
	}
	return best
}

func offeredTerms(sku *baremetalv1.BareMetalSku) []int32 {
	var out []int32
	for _, o := range sku.GetOffers() {
		out = append(out, o.GetTermMonths())
	}
	return out
}

func termText(months int32) string {
	if months == 1 {
		return "month to month"
	}
	return fmt.Sprintf("%d months", months)
}

func termsText(terms []int32) string {
	var out []string
	for _, t := range terms {
		out = append(out, termText(t))
	}
	return strings.Join(out, ", ")
}

func partPrice(o *baremetalv1.BareMetalBuildOption, months int32) (string, bool) {
	for _, p := range o.GetPrices() {
		if p.GetTermMonths() == months {
			return output.Money(p.GetMonthlyMinor(), ""), true
		}
	}
	return "", false
}

// chooseText is how many of a group's choices a build takes.
func chooseText(g *baremetalv1.BareMetalBuildGroup) string {
	switch {
	case g.GetKind() != baremetalv1.BuildGroupKind_BUILD_GROUP_KIND_COUNTED:
		return "one"
	case g.GetMinTotal() == g.GetMaxTotal():
		return fmt.Sprintf("%d in all", g.GetMaxTotal())
	default:
		return fmt.Sprintf("%d to %d in all", g.GetMinTotal(), g.GetMaxTotal())
	}
}

func requiresText(o *baremetalv1.BareMetalBuildOption) string {
	var out []string
	for _, r := range o.GetRequires() {
		out = append(out, r.GetGroupKey()+"="+strings.Join(r.GetOptionKeys(), "|"))
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ", ")
}

func stockText(s *baremetalv1.BareMetalStockInfo) string {
	switch s.GetState() {
	case baremetalv1.StockState_STOCK_STATE_IN_STOCK:
		return "in stock"
	case baremetalv1.StockState_STOCK_STATE_SOLD_AHEAD, baremetalv1.StockState_STOCK_STATE_BUILT_TO_ORDER:
		if s.GetEtaBusinessDays() == 1 {
			return "about 1 business day"
		}
		return fmt.Sprintf("about %d business days", s.GetEtaBusinessDays())
	case baremetalv1.StockState_STOCK_STATE_SOLD_OUT:
		return "sold out"
	default:
		return "unknown"
	}
}

// --- What to order ------------------------------------------------------------------------

// orderSelection is what is ordered: a server, term, addresses and parts, or a saved price, which
// fixes all four.
type orderSelection struct {
	sku, savedPrice, payment string
	term, prefixLen          int32
	parts                    []string
}

func (s *orderSelection) addFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&s.sku, "sku", "", "server to order, from baremetal catalog list")
	f.Int32Var(&s.term, "term", 0, "contract length in months; 1 is month to month")
	f.Int32Var(&s.prefixLen, "ipv4-prefix-len", 0, "public IPv4 block size: 32 (one address, the default) / 31 / 30 / 29 / 28")
	f.StringArrayVar(&s.parts, "part", nil, "chosen part of a server built to order, as GROUP=CHOICE or GROUP=CHOICE:QUANTITY (repeatable; see baremetal catalog parts)")
	f.StringVar(&s.savedPrice, "saved-price", "", "order at a saved price, from baremetal saved-prices list, instead of --sku, --term, --ipv4-prefix-len and --part")
	f.StringVar(&s.payment, "payment", "", "wallet or invoice (defaults to what the account and the amount call for)")
}

func (s *orderSelection) previewRequest(project string) (*baremetalv1.PreviewBareMetalOrderRequest, error) {
	method, err := parseCollectionMethod(s.payment)
	if err != nil {
		return nil, err
	}
	req := &baremetalv1.PreviewBareMetalOrderRequest{ProjectName: project, CollectionMethod: method}
	if s.savedPrice != "" {
		if s.sku != "" || s.term != 0 || s.prefixLen != 0 || len(s.parts) > 0 {
			return nil, refuse("a saved price already fixes the server, term, addresses and parts: leave out --sku, --term, --ipv4-prefix-len and --part")
		}
		req.BuildQuoteName = qualifyName(s.savedPrice, savedPricePrefix)
		return req, nil
	}
	if s.sku == "" {
		return nil, refuse("choose a server with --sku (see `metalhost baremetal catalog list`), or a saved price with --saved-price")
	}
	if s.term < 1 {
		return nil, refuse("choose the contract length in months with --term; 1 is month to month")
	}
	req.SkuName = qualifyName(s.sku, skuPrefix)
	req.TermMonths = s.term
	req.PublicIpv4PrefixLen = s.addressBlock()
	req.BuildSelections, err = parseParts(s.parts)
	return req, err
}

func (s *orderSelection) addressBlock() int32 {
	if s.prefixLen == 0 {
		return addressPrefixLen
	}
	return s.prefixLen
}

func parseCollectionMethod(raw string) (baremetalv1.CollectionMethod, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return baremetalv1.CollectionMethod_COLLECTION_METHOD_UNSPECIFIED, nil
	case "wallet":
		return baremetalv1.CollectionMethod_COLLECTION_METHOD_WALLET, nil
	case "invoice":
		return baremetalv1.CollectionMethod_COLLECTION_METHOD_INVOICE, nil
	default:
		return 0, refuse("invalid --payment %q: want wallet or invoice", raw)
	}
}

// parseParts reads GROUP=CHOICE and GROUP=CHOICE:QUANTITY. Whether a part exists and fits is the
// server's to say. The quantity follows a colon because a choice's own key may end in digits.
func parseParts(raw []string) ([]*baremetalv1.BareMetalBuildSelection, error) {
	var out []*baremetalv1.BareMetalBuildSelection
	for _, part := range raw {
		group, choice, ok := strings.Cut(strings.TrimSpace(part), "=")
		choice, count, counted := strings.Cut(choice, ":")
		group, choice, count = strings.TrimSpace(group), strings.TrimSpace(choice), strings.TrimSpace(count)
		quantity := 1
		if counted {
			n, err := strconv.ParseInt(count, 10, 32)
			if err != nil || n < 1 {
				return nil, refuse("invalid --part %q: the quantity after the colon must be a whole number of at least 1", part)
			}
			quantity = int(n)
		}
		if !ok || group == "" || choice == "" {
			return nil, refuse("invalid --part %q: want GROUP=CHOICE or GROUP=CHOICE:QUANTITY", part)
		}
		out = append(out, &baremetalv1.BareMetalBuildSelection{GroupKey: group, OptionKey: choice, Quantity: int32(quantity)})
	}
	return out, nil
}

// missingParts adds to the refusal of a server without its parts how they are chosen here.
func missingParts(err error, req *baremetalv1.PreviewBareMetalOrderRequest) error {
	info, _ := errorInfoOf(err)
	if info.Metadata["field"] != "build_selections" || len(req.GetBuildSelections()) > 0 {
		return err
	}
	return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
		"%s (%s)\nThis server is built to order. See its parts with `metalhost baremetal catalog parts %s`, then add --part GROUP=CHOICE for each one you choose.",
		errorText(err), info.Reason, lastSegment(req.GetSkuName()))}
}

// --- Preview ------------------------------------------------------------------------------

func bmPreviewCommand(opts *rootOptions) *cobra.Command {
	var sel orderSelection
	cmd := &cobra.Command{
		Use:   "preview",
		Short: "Show what an order would cost and commit to, without ordering",
		Args:  cobra.NoArgs,
		Example: examples(`
  metalhost baremetal preview --sku SKU --term 12
  metalhost baremetal preview --sku SKU --term 12 --part GROUP=CHOICE --part GROUP=CHOICE:QUANTITY`),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			project, err := requireProject(cc, "")
			if err != nil {
				return err
			}
			req, err := sel.previewRequest(project)
			if err != nil {
				return err
			}
			resp, err := client.PreviewBareMetalOrder(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return missingParts(err, req)
			}
			if !cc.tableFormat() {
				return cc.write(resp.Msg)
			}
			w := cmd.OutOrStdout()
			if err := writeOrderSummary(w, resp.Msg, nil); err != nil {
				return err
			}
			if problems := blockerTexts(resp.Msg.GetBlockers()); len(problems) > 0 {
				fmt.Fprintf(w, "\nThis cannot be ordered yet:\n%s\n", bullets(problems))
				return nil
			}
			fmt.Fprintf(w, "\nTo order it: metalhost baremetal order NAME, with the same flags plus --ssh-key-name KEY%s.\nFrom a script, add --yes%s.\n",
				acceptTermsText(resp.Msg), expectText(resp.Msg.GetPrice()))
			return nil
		}),
	}
	sel.addFlags(cmd)
	return cmd
}

func acceptTermsText(p *baremetalv1.PreviewBareMetalOrderResponse) string {
	if p.GetTermsVersion() == "" {
		return ""
	}
	return " --accept-terms " + p.GetTermsVersion()
}

func expectText(price *baremetalv1.BareMetalPriceBreakdown) string {
	return fmt.Sprintf(" --expect-monthly-minor %d --expect-prepayment-minor %d", price.GetMonthlyTotalMinor(), price.GetPrepaymentMinor())
}

func bullets(lines []string) string { return "  - " + strings.Join(lines, "\n  - ") }

// blockerTexts says what stops an order, in the server's words.
func blockerTexts(blockers []*baremetalv1.BareMetalOrderBlocker) []string {
	var out []string
	for _, b := range blockers {
		text := fmt.Sprintf("%s (%s)", b.GetMessage(), b.GetReason())
		if b.GetReason() == "ALREADY_EXISTS" {
			// The name may be taken by this very order, placed by a request whose answer was lost.
			text += " You may have ordered it already: check `metalhost baremetal orders list` before you order under another name."
		} else if hint := hintForReason(b.GetReason()); hint != "" {
			text += " " + hint
		}
		out = append(out, text)
	}
	return out
}

// noRemoteConsole says what it means that a server has none, before anybody orders it.
const noRemoteConsole = "none. If you can no longer sign in to the server, only a reinstall helps, and that wipes its OS disk"

// writeOrderSummary prints what an order is for, costs and commits to. setup is how the server is set
// up, when that was asked for too.
func writeOrderSummary(w io.Writer, p *baremetalv1.PreviewBareMetalOrderResponse, setup [][2]string) error {
	price := p.GetPrice()
	money := func(minor int64) string { return output.Money(minor, price.GetCurrency()) }
	pairs := [][2]string{
		{"Server", fmt.Sprintf("%s (%s) in %s", p.GetSku().GetDisplayName(), lastSegment(p.GetSku().GetName()), skuLocation(p.GetSku()))},
	}
	if summary := p.GetBuild().GetSummary(); summary != "" {
		pairs = append(pairs, [2]string{"Parts", summary})
	}
	if p.GetSku().GetRemoteConsole() == baremetalv1.RemoteConsole_REMOTE_CONSOLE_NONE {
		pairs = append(pairs, [2]string{"Remote console", noRemoteConsole})
	}
	pairs = append(pairs, setup...)
	pairs = append(pairs,
		[2]string{"Contract", termText(p.GetTermMonths()) + renewalText(p)},
		[2]string{"Public IPv4 addresses", strconv.Itoa(int(price.GetIpv4Count()))},
	)

	monthly := fmt.Sprintf("%s before tax (server %s, IPv4 %s)", money(price.GetMonthlyTotalMinor()), money(price.GetServerMonthlyMinor()), money(price.GetIpv4MonthlyMinor()))
	if price.GetTaxEstimateAvailable() {
		monthly += fmt.Sprintf(", plus about %s tax", money(price.GetMonthlyTaxEstimateMinor()))
	}
	pairs = append(pairs, [2]string{"Monthly total", monthly})

	paid := "nothing"
	if price.GetPrepaymentMinor() > 0 {
		paid = money(price.GetPrepaymentMinor()) + " before tax"
		if price.PrepaymentTaxEstimateMinor != nil {
			paid += fmt.Sprintf(", plus about %s tax", money(price.GetPrepaymentTaxEstimateMinor()))
		}
		paid = sentences(paid+".", price.GetPrepaymentExplanation(), prepaymentRefund)
	}
	pairs = append(pairs, [2]string{"Paid in advance", paid})

	if mc := price.GetMinimumCommitment(); mc != nil {
		pairs = append(pairs, [2]string{"Minimum commitment", sentences(money(mc.GetTotalMinor())+" before tax.", mc.GetExplanation())})
	}

	delivery := stockText(p.GetStock())
	if p.GetApprovalRequired() {
		delivery += " (an estimate, confirmed when we approve the order)"
	} else if p.GetStock().GetEtaBusinessDays() > 0 {
		delivery += " (an estimate)"
	}
	pairs = append(pairs,
		[2]string{"Delivery", delivery},
		[2]string{"Payment", paymentText(p)},
		[2]string{"Agreement", agreementText(p)},
	)
	if p.GetApprovalRequired() {
		pairs = append(pairs, [2]string{"Approval", "we review this order before it is confirmed"})
	}
	return output.WritePairs(w, pairs)
}

// prepaymentRefund says when cancelling returns a paid advance payment. What of it comes back when the
// service ends is in the server's explanation of the price.
const prepaymentRefund = "Once paid, it goes back to your wallet if you cancel the order before it is confirmed. " +
	"After that you cannot get it back by cancelling, unless a server is so late that you can cancel it."

func sentences(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func renewalText(p *baremetalv1.PreviewBareMetalOrderResponse) string {
	switch {
	case p.GetRenewalPolicy() == baremetalv1.RenewalPolicy_RENEWAL_POLICY_RENEW_12_MONTHS:
		return fmt.Sprintf(", then renews for 12 months unless either side gives %d days' notice", p.GetNoticeDays())
	case p.GetTermMonths() > 1 && p.GetRenewalPolicy() == baremetalv1.RenewalPolicy_RENEWAL_POLICY_MONTH_TO_MONTH:
		return ", then continues month to month"
	default:
		return ""
	}
}

// paymentText is how the order is paid and when what is due in advance is taken.
func paymentText(p *baremetalv1.PreviewBareMetalOrderResponse) string {
	when := "when the order is placed"
	switch {
	case p.GetAgreementPath() == baremetalv1.AgreementPath_AGREEMENT_PATH_SIGNED:
		when = "after both sides sign the order form"
	case p.GetApprovalRequired():
		when = "once we approve the order"
	}
	prepaid := p.GetPrice().GetPrepaymentMinor() > 0
	if p.GetCollectionMethod() == baremetalv1.CollectionMethod_COLLECTION_METHOD_INVOICE {
		if !prepaid {
			return "by invoice"
		}
		return "by invoice; the advance payment is invoiced " + when
	}
	if !prepaid {
		return "from the wallet"
	}
	text := "from the wallet; the advance payment is taken " + when
	if short := p.GetWallet().GetPrepaymentShortfallMinor(); short > 0 {
		text += fmt.Sprintf(". The wallet needs %s more for it", output.Money(short, p.GetPrice().GetCurrency()))
		if charge := p.GetWallet().GetEstimatedAutoTopUpMinor(); charge > 0 {
			text += fmt.Sprintf("; automatic top-up will charge your card about %s", output.Money(charge, p.GetPrice().GetCurrency()))
		}
		if promotional := p.GetWallet().GetPromotionalMinor(); promotional > 0 {
			text += fmt.Sprintf(". The %s of promotional credit in it cannot pay for servers", output.Money(promotional, p.GetPrice().GetCurrency()))
		}
	}
	return text
}

func agreementText(p *baremetalv1.PreviewBareMetalOrderResponse) string {
	var out []string
	if p.GetTermsVersion() != "" {
		out = append(out, fmt.Sprintf("service terms version %s, %s", p.GetTermsVersion(), p.GetTermsUrl()))
	}
	if p.GetAgreementPath() == baremetalv1.AgreementPath_AGREEMENT_PATH_SIGNED {
		form := "an order form to sign in the web app"
		if p.GetMsaRequired() {
			form = "a master agreement, unless one already covers this order, and an order form, both signed in the web app"
		}
		out = append(out, form)
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, "; ")
}

// --- Placing an order ---------------------------------------------------------------------

type orderFlags struct {
	orderSelection
	osImage, hostname, user, userDataFile string
	sshKeyNames                           []string
	poNumber, note                        string
	acceptTerms, idempotencyKey           string
	yes                                   bool
	expectMonthly, expectPrepayment       int64
}

const (
	orderedFromCatalog = "bare-metal servers are ordered from the catalog: metalhost baremetal catalog list"
	notForOrders       = "is not available for servers ordered from the catalog"
)

// removedOrderFlags were for leasing one named host, which the API no longer offers. They still
// parse, so an old command line gets the explanation instead of "unknown flag". The first one given
// is answered, so those that mean the old kind of order come first.
var removedOrderFlags = []struct{ name, answer string }{
	{"host", "is no longer supported; " + orderedFromCatalog},
	{"billing-mode", "is no longer supported; " + orderedFromCatalog},
	{"autorenew", "is no longer supported; " + orderedFromCatalog},
	{"user-data", "is no longer supported; put the setup script in a file and pass --user-data-file"},
	{"custom-image-url", notForOrders},
	{"label", notForOrders},
	{"annotation", notForOrders},
}

func bmOrderCommand(opts *rootOptions) *cobra.Command {
	var f orderFlags
	cmd := &cobra.Command{
		Use:     "order NAME",
		Aliases: []string{"create", "lease"},
		Short:   "Order a server from the catalog (NAME is what the server will be called)",
		Long: `Order a server from the catalog.

The order takes the advance payment shown and commits your organization to the minimum
commitment shown. If you cancel the order before it is confirmed, the payment goes back to
your wallet. The order is previewed first and asks before it is placed. When there are service
terms to accept, nothing is ordered unless --accept-terms names their current version.

The server is set up with the operating system, login user and SSH keys shown. An order needs
an SSH key or a setup script, because nobody could sign in to the server without one.

With --yes, or when no one can answer the question, state the price as well with
--expect-monthly-minor and --expect-prepayment-minor. The order is refused when the price
is not exactly that.

If you do not see the order after placing it, run the same command again with the
--idempotency-key it printed. That shows the order if it was placed and places it if it was
not; it never orders twice.`,
		Args: cobra.ExactArgs(1),
		Example: examples(`
  metalhost baremetal order web-1 --sku SKU --term 12 --os-image ubuntu-24-04 \
      --ssh-key-name laptop --accept-terms VERSION`),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, flag := range removedOrderFlags {
				if cmd.Flags().Changed(flag.name) {
					return refuse("--%s %s", flag.name, flag.answer)
				}
			}
			return withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
				return placeOrder(cmd, cc, client, args[0], &f)
			})(cmd, args)
		},
	}
	f.addFlags(cmd)
	fl := cmd.Flags()
	fl.StringVar(&f.osImage, "os-image", defaultOSImage, "image id of the operating system to install, like debian-12 for Debian 12. \"metalhost vm image list\" lists the images, and the order page of the web app shows the systems on offer")
	fl.StringVar(&f.hostname, "hostname", "", "cloud-init hostname")
	fl.StringVar(&f.user, "user", defaultLoginUser, "login user to create")
	fl.StringSliceVar(&f.sshKeyNames, "ssh-key-name", nil, "SSH key of the project that may log in, by its name from metalhost get ssh-key (repeatable; required without --user-data-file)")
	fl.StringVar(&f.userDataFile, "user-data-file", "", "file with a setup script (cloud-init user data) for the first boot")
	fl.StringVar(&f.poNumber, "po-number", "", "purchase order number to print on invoices")
	fl.StringVar(&f.note, "note", "", "note for us about this order")
	fl.StringVar(&f.acceptTerms, "accept-terms", "", "version of the service terms you accept, from baremetal preview")
	fl.Int64Var(&f.expectMonthly, "expect-monthly-minor", 0, "refuse the order unless the monthly total before tax is exactly this many cents")
	fl.Int64Var(&f.expectPrepayment, "expect-prepayment-minor", 0, "refuse the order unless the advance payment before tax is exactly this many cents")
	fl.StringVar(&f.idempotencyKey, "idempotency-key", "", "key of an earlier attempt, to finish that one instead of ordering again")
	fl.BoolVar(&f.yes, "yes", false, "skip the interactive confirmation prompt (needs both --expect flags)")
	for _, flag := range removedOrderFlags {
		if flag.name == "autorenew" {
			fl.Bool(flag.name, false, "")
		} else {
			fl.StringArray(flag.name, nil, "")
		}
		_ = fl.MarkHidden(flag.name)
	}
	return cmd
}

func placeOrder(cmd *cobra.Command, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient, name string, f *orderFlags) error {
	project, err := requireProject(cc, "")
	if err != nil {
		return err
	}
	previewReq, err := f.previewRequest(project)
	if err != nil {
		return err
	}
	server, err := f.serverConfig(name, project)
	if err != nil {
		return err
	}
	stderr := cmd.ErrOrStderr()

	// An attempt that is being finished may already be an order. Its name is then taken, so a
	// preview would only say to choose another one, which would order a second server.
	if f.idempotencyKey != "" {
		order, line, err := findOrder(cmd, cc, client, project, server.GetName())
		if err != nil {
			return err
		}
		if order != nil {
			differences, err := f.orderDifferences(cmd, client, order, line, previewReq, server)
			if err != nil {
				return err
			}
			if len(differences) > 0 {
				return refuse("nothing was ordered: %s is already the name of a server in %s, and that order is not the one asked for:\n%s\nTo order this server as well, choose another name.",
					lastSegment(server.GetName()), order.GetName(), bullets(differences))
			}
			fmt.Fprintf(stderr, "%s is already ordered, so nothing new was ordered. This is its order.\n", lastSegment(server.GetName()))
			if err := cc.write(order); err != nil {
				return err
			}
			sayUnfunded(cmd, order)
			return nil
		}
	}

	previewReq.Server = server
	resp, err := client.PreviewBareMetalOrder(cmd.Context(), connect.NewRequest(previewReq))
	if err != nil {
		return missingParts(err, previewReq)
	}
	preview, price := resp.Msg, resp.Msg.GetPrice()
	if err := writeOrderSummary(stderr, preview, f.setupPairs(server)); err != nil {
		return err
	}
	fmt.Fprintln(stderr)
	if problems := orderProblems(cmd, preview, f); len(problems) > 0 {
		return refuse("nothing was ordered:\n%s", bullets(problems))
	}
	if err := confirm(cmd, f.yes, orderQuestion(server.GetName(), preview)); err != nil {
		return err
	}

	key := f.idempotencyKey
	if key == "" {
		key = newRequestID()
	}
	// Said before the request leaves: a process killed while it waits says nothing more.
	fmt.Fprintf(stderr, "Placing the order. If you do not see it below, run the same command again with\n  --idempotency-key %s\nIt will not order twice.\n\n", key)
	placed, err := client.PlaceBareMetalOrder(cmd.Context(), connect.NewRequest(&baremetalv1.PlaceBareMetalOrderRequest{
		ProjectName: previewReq.GetProjectName(), SkuName: previewReq.GetSkuName(), TermMonths: previewReq.GetTermMonths(),
		PublicIpv4PrefixLen: previewReq.GetPublicIpv4PrefixLen(), BuildSelections: previewReq.GetBuildSelections(),
		BuildQuoteName: previewReq.GetBuildQuoteName(),
		Server:         server, PoNumber: f.poNumber, CustomerNote: f.note,
		// What was shown and confirmed: the server refuses the order when any of it changed.
		AcceptedTermsVersion: preview.GetTermsVersion(), ExpectedStockState: preview.GetStock().GetState(),
		ExpectedEtaBusinessDays: preview.GetStock().GetEtaBusinessDays(), ExpectedMonthlyTotalMinor: price.GetMonthlyTotalMinor(),
		ExpectedPrepaymentMinor: price.GetPrepaymentMinor(), ExpectedPriceListNumber: preview.GetPriceListNumber(),
		CollectionMethod: preview.GetCollectionMethod(), IdempotencyKey: key,
	}))
	if err != nil {
		return placeFailure(err, key)
	}
	order := placed.Msg.GetOrder()
	if err := cc.write(order); err != nil {
		return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf(
			"the order was placed as %s, but it could not be printed (%v).\nTo see it, run the same command again with --idempotency-key %s; it will not order twice.", order.GetName(), err, key)}
	}
	switch order.GetState() {
	case baremetalv1.OrderState_ORDER_STATE_DECLINED, baremetalv1.OrderState_ORDER_STATE_CANCELLED, baremetalv1.OrderState_ORDER_STATE_EXPIRED:
		return refuse("the order with this idempotency key is %s, so no server is coming. To order again, leave out --idempotency-key",
			strings.ToLower(output.EnumName(order.GetState())))
	}
	sayUnfunded(cmd, order)
	return nil
}

// sayUnfunded follows an order that is placed but not paid, because the wallet has too little. It
// expires unless funds are added.
func sayUnfunded(cmd *cobra.Command, order *baremetalv1.BareMetalOrder) {
	if text := unpaidText(order); text != "" && order.GetPrepaymentWaitingForFunds() {
		fmt.Fprintf(cmd.ErrOrStderr(), "\nThe order is placed, but %s.\n", text)
	}
}

// unpaidText is why the advance payment of an order is not paid and what to do about it, or "" when
// the order does not wait for one.
func unpaidText(order *baremetalv1.BareMetalOrder) string {
	if order.GetState() != baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY {
		return ""
	}
	id := lastSegment(order.GetName())
	switch {
	case order.GetPrepaymentWaitingForFunds(), order.GetNextAction() == baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_FUND_WALLET:
		text := fmt.Sprintf("the wallet has too little for its advance payment of %s before tax.\nAdd funds in the web app or with `metalhost wallet top-up stripe`, then run `metalhost baremetal orders pay %s`",
			output.Money(order.GetPrepaymentTotalMinor(), order.GetCurrency()), id)
		if deadline := order.GetStateDeadlineUnix(); deadline > 0 {
			text += fmt.Sprintf(" before %s UTC, when the order expires", time.Unix(deadline, 0).UTC().Format("2006-01-02 15:04"))
		}
		return text + ". Promotional credit cannot pay for servers"
	case order.GetNextAction() == baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_PAY_INVOICE:
		text := "its advance payment is due by invoice and is not paid yet"
		if invoice := order.GetPrepaymentInvoiceName(); invoice != "" {
			text += fmt.Sprintf(". See how to pay it with `metalhost baremetal invoices get %s`", lastSegment(invoice))
		}
		return text
	default:
		return fmt.Sprintf("its payment is not finished yet. Look at it again with `metalhost baremetal orders get %s`", id)
	}
}

// serverConfig is how the ordered server is set up. A server that nobody could sign in to is refused:
// it would be paid for from its handover on, and only a reinstall could open it.
func (f *orderFlags) serverConfig(name, project string) (*baremetalv1.BareMetalServerConfig, error) {
	server := &baremetalv1.BareMetalServerConfig{
		Name:    qualifyName(name, serverPrefix),
		OsImage: strings.TrimSpace(defaultString(f.osImage, defaultOSImage)), Hostname: strings.TrimSpace(f.hostname),
		LinuxUsername: strings.TrimSpace(defaultString(f.user, defaultLoginUser)),
	}
	server.SshKeyNames = qualifySSHKeys(f.sshKeyNames, project)
	if f.userDataFile != "" {
		script, err := readSetupScript(f.userDataFile, "ordered")
		if err != nil {
			return nil, err
		}
		server.UserData = script
	}
	if len(server.SshKeyNames) == 0 && server.UserData == "" && !noOS(server) {
		return nil, refuse("nothing was ordered: choose at least one SSH key with --ssh-key-name (`metalhost get ssh-key` lists them). Without a key or a setup script (--user-data-file) nobody could sign in to the server")
	}
	return server, nil
}

// qualifySSHKeys completes SSH key names with the project of their server, which is the only one whose
// keys it takes: `get ssh-key` shows a key without it. Empty names are left out.
func qualifySSHKeys(names []string, project string) []string {
	var out []string
	for _, name := range names {
		if name = qualifyName(name, strings.TrimSpace(project)+"/ssh-keys/"); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// readSetupScript reads a file with cloud-init user data. An empty one is refused, because the API
// takes it for no script. done is what then was not done, for the message.
func readSetupScript(path, done string) (string, error) {
	script, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(script)) == "" {
		return "", refuse("nothing was %s: the setup script %s is empty", done, path)
	}
	return string(script), nil
}

// noOS reports a server ordered without an operating system: there is nobody to give access to yet.
func noOS(server *baremetalv1.BareMetalServerConfig) bool {
	return strings.EqualFold(server.GetOsImage(), "none")
}

func (f *orderFlags) setupPairs(server *baremetalv1.BareMetalServerConfig) [][2]string {
	if noOS(server) {
		return [][2]string{{"Operating system", "none"}}
	}
	login := server.GetLinuxUsername() + ", without an SSH key"
	if keys := server.GetSshKeyNames(); len(keys) > 0 {
		login = server.GetLinuxUsername() + ", with SSH key " + strings.Join(keys, ", ")
	}
	pairs := [][2]string{{"Operating system", server.GetOsImage()}, {"Login", login}}
	if server.GetUserData() != "" {
		pairs = append(pairs, [2]string{"Setup script", f.userDataFile})
	}
	return pairs
}

// orderDifferences is what sets the order that has the server's name apart from what is asked for
// now. The name alone does not make it this command's order: scripts give a new key on every run,
// and the API does not say which key placed an order. So everything asked for that the order shows
// is compared.
func (f *orderFlags) orderDifferences(cmd *cobra.Command, client baremetalv1connect.BareMetalOrderServiceClient, order *baremetalv1.BareMetalOrder, line *baremetalv1.BareMetalOrderLine, req *baremetalv1.PreviewBareMetalOrderRequest, server *baremetalv1.BareMetalServerConfig) ([]string, error) {
	var out []string
	compare := func(what, ordered, asked string) {
		if ordered != asked {
			out = append(out, fmt.Sprintf("%s: %s, not %s", what, defaultString(ordered, "none"), defaultString(asked, "none")))
		}
	}
	compare("Project", order.GetProjectName(), strings.TrimSpace(req.GetProjectName()))
	if saved := req.GetBuildQuoteName(); saved != "" {
		// The saved price fixes the server, term, addresses, parts and network, and names the order it was
		// used for.
		resp, err := client.GetBareMetalBuildQuote(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalBuildQuoteRequest{Name: saved}))
		if err != nil {
			return nil, err
		}
		if resp.Msg.GetQuote().GetOrderName() != order.GetName() {
			out = append(out, fmt.Sprintf("Price: not the saved price %s", lastSegment(saved)))
		}
	} else {
		compare("Server", lastSegment(line.GetSkuName()), lastSegment(req.GetSkuName()))
		compare("Contract", termText(line.GetTermMonths()), termText(req.GetTermMonths()))
		compare("Public IPv4 block", fmt.Sprintf("/%d", line.GetPublicIpv4PrefixLen()), fmt.Sprintf("/%d", req.GetPublicIpv4PrefixLen()))
		compare("Parts", partsText(line.GetBuild().GetParts()), partsText(req.GetBuildSelections()))
		compare("Network", networkText(line.GetNetworkAttachment().GetMode()), networkText(req.GetNetworkAttachment().GetMode()))
	}
	setup := line.GetServer()
	compare("Operating system", defaultString(setup.GetOsImage(), defaultOSImage), server.GetOsImage())
	compare("Hostname", setup.GetHostname(), server.GetHostname())
	compare("Login user", defaultString(setup.GetLinuxUsername(), defaultLoginUser), server.GetLinuxUsername())
	compare("SSH keys", sortedList(setup.GetSshKeyNames()), sortedList(server.GetSshKeyNames()))
	script := map[bool]string{true: "given"}
	compare("Setup script", script[setup.GetUserDataSet()], script[server.GetUserData() != ""])
	compare("Purchase order", order.GetPoNumber(), strings.TrimSpace(f.poNumber))
	if method := req.GetCollectionMethod(); method != baremetalv1.CollectionMethod_COLLECTION_METHOD_UNSPECIFIED {
		compare("Payment", output.EnumName(order.GetCollectionMethod()), output.EnumName(method))
	}
	return out, nil
}

// networkText is which networks a server is on. Servers are ordered here on the public one only.
func networkText(mode baremetalv1.BareMetalNetworkMode) string {
	switch mode {
	case baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_UNSPECIFIED, baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_PUBLIC_ONLY:
		return "public only"
	case baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_PRIVATE_ONLY:
		return "private only"
	case baremetalv1.BareMetalNetworkMode_BARE_METAL_NETWORK_MODE_DUAL:
		return "public and private"
	default:
		return output.EnumName(mode)
	}
}

// partsText lists parts the way --part takes them, in one order.
func partsText[P interface {
	GetGroupKey() string
	GetOptionKey() string
	GetQuantity() int32
}](parts []P) string {
	var out []string
	for _, p := range parts {
		out = append(out, fmt.Sprintf("%s=%s:%d", p.GetGroupKey(), p.GetOptionKey(), p.GetQuantity()))
	}
	return sortedList(out)
}

func sortedList(names []string) string {
	return strings.Join(slices.Sorted(slices.Values(names)), ", ")
}

// findOrder returns the organization's order for a server name, and the order's line for it. A name
// belongs to one order until that server's line has ended or was cancelled.
func findOrder(cmd *cobra.Command, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient, project, server string) (*baremetalv1.BareMetalOrder, *baremetalv1.BareMetalOrderLine, error) {
	org, err := projectOrganization(cmd, cc, project)
	if err != nil {
		return nil, nil, err
	}
	req := &baremetalv1.ListBareMetalOrdersRequest{OrganizationName: org, PageSize: 100}
	for {
		resp, err := client.ListBareMetalOrders(cmd.Context(), connect.NewRequest(req))
		if err != nil {
			return nil, nil, err
		}
		for _, order := range resp.Msg.GetOrders() {
			for _, line := range order.GetLines() {
				if line.GetServer().GetName() != server {
					continue
				}
				switch line.GetState() {
				case baremetalv1.OrderLineState_ORDER_LINE_STATE_ENDED, baremetalv1.OrderLineState_ORDER_LINE_STATE_CANCELLED:
				default:
					return order, line, nil
				}
			}
		}
		req.PageToken = resp.Msg.GetNextPageToken()
		if req.PageToken == "" {
			return nil, nil, nil
		}
	}
}

// orderProblems is everything that stops the previewed order from being placed as asked, together,
// so one run tells a script all it lacks.
func orderProblems(cmd *cobra.Command, preview *baremetalv1.PreviewBareMetalOrderResponse, f *orderFlags) []string {
	out := blockerTexts(preview.GetBlockers())
	if v := preview.GetTermsVersion(); v != "" && f.acceptTerms != v {
		if f.acceptTerms == "" {
			out = append(out, fmt.Sprintf("Read the service terms at %s. To accept them, add --accept-terms %s", preview.GetTermsUrl(), v))
		} else {
			out = append(out, fmt.Sprintf("The current service terms are version %s, not %s. Read them at %s. To accept them, use --accept-terms %s", v, f.acceptTerms, preview.GetTermsUrl(), v))
		}
	}
	price := preview.GetPrice()
	unattended := f.yes || !stdinIsTerminal(cmd)
	for _, stated := range []struct {
		flag, what   string
		value, price int64
	}{
		{"expect-monthly-minor", "monthly total", f.expectMonthly, price.GetMonthlyTotalMinor()},
		{"expect-prepayment-minor", "advance payment", f.expectPrepayment, price.GetPrepaymentMinor()},
	} {
		amount := output.Money(stated.price, price.GetCurrency())
		switch given := cmd.Flags().Changed(stated.flag); {
		case given && stated.value != stated.price:
			out = append(out, fmt.Sprintf("The %s is %s, not the %s stated with --%s", stated.what, amount, output.Money(stated.value, price.GetCurrency()), stated.flag))
		case !given && unattended:
			out = append(out, fmt.Sprintf("State the price to order without being asked: the %s is %s, so add --%s %d", stated.what, amount, stated.flag, stated.price))
		}
	}
	return out
}

func orderQuestion(server string, p *baremetalv1.PreviewBareMetalOrderResponse) string {
	price := p.GetPrice()
	money := func(minor int64) string { return output.Money(minor, price.GetCurrency()) }
	text := fmt.Sprintf("Order %s for %s a month, with %s paid in advance", lastSegment(server), money(price.GetMonthlyTotalMinor()), money(price.GetPrepaymentMinor()))
	if mc := price.GetMinimumCommitment(); mc != nil {
		text += fmt.Sprintf(" and a minimum commitment of %s", money(mc.GetTotalMinor()))
	}
	return text + ", all before tax?"
}

// placeFailure tells a refusal, after which nothing was ordered, from an answer that never came.
func placeFailure(err error, key string) error {
	if outcomeUnknown(err) {
		return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf(
			"we do not know whether the order was placed (%s).\nRun the same command again with --idempotency-key %s; it will not order twice.", errorText(err), key)}
	}
	if info, _ := errorInfoOf(err); info.Reason == "CONFLICT" {
		return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
			"%s (CONFLICT)\nSee what was ordered with `metalhost baremetal orders list`. To place a new order, leave out --idempotency-key.", errorText(err))}
	}
	return err
}

// errorText is an API error's message without its code.
func errorText(err error) string {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Message()
	}
	return err.Error()
}

// --- Orders -------------------------------------------------------------------------------

func bmOrdersCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "orders", Short: "Follow, pay and cancel your server orders"}

	var pages pageFlags
	var open bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List the organization's server orders (--project narrows it to one project)",
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			req := &baremetalv1.ListBareMetalOrdersRequest{OpenOnly: open, ProjectName: opts.project, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}
			var err error
			if opts.project != "" {
				req.OrganizationName, err = projectOrganization(cmd, cc, opts.project)
			} else {
				req.OrganizationName, err = requireOrgName(cc)
			}
			if err != nil {
				return err
			}
			page, err := invokeList(cmd, client.ListBareMetalOrders, req, pages.all)
			if err != nil {
				return err
			}
			var rows [][]string
			for _, o := range page.(*baremetalv1.ListBareMetalOrdersResponse).GetOrders() {
				rows = append(rows, []string{
					orderServers(o), o.GetReference(), lastSegment(o.GetName()), output.EnumName(o.GetState()), nextStep(o),
					output.Money(o.GetMonthlyTotalMinor(), o.GetCurrency()), output.Money(o.GetPrepaymentTotalMinor(), o.GetCurrency()), output.Age(o.GetPlacedAtUnix()),
				})
			}
			return cc.writeRows(page, []string{"SERVER", "REFERENCE", "ORDER", "STATE", "NEXT", "MONTHLY", "IN ADVANCE", "AGE"}, rows)
		}),
	}
	addPageFlags(list, &pages)
	list.Flags().BoolVar(&open, "open", false, "only orders that are not finished")

	get := &cobra.Command{
		Use:   "get ORDER",
		Short: "Show an order: its state, steps and what happens next",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			resp, err := invoke(cmd, client.GetBareMetalOrder, &baremetalv1.GetBareMetalOrderRequest{Name: qualifyName(args[0], orderPrefix)})
			if err != nil {
				return err
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}

	var yes bool
	cancel := &cobra.Command{
		Use:   "cancel ORDER",
		Short: "Cancel an order that is not confirmed yet",
		Long: `Cancel an order that is not confirmed yet.

What you paid in advance for it goes back to your wallet.

A confirmed order is not cancelled here. If a server of it can be cancelled because it is
late, the command shows from which date. You cancel that server with
"metalhost baremetal orders cancel-server ORDER SERVER".`,
		Args: cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			name := qualifyName(args[0], orderPrefix)
			got, err := client.GetBareMetalOrder(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalOrderRequest{Name: name}))
			if err != nil {
				return err
			}
			order := got.Msg.GetOrder()
			switch order.GetState() {
			case baremetalv1.OrderState_ORDER_STATE_CONFIRMED:
				return refuseConfirmed(order)
			case baremetalv1.OrderState_ORDER_STATE_COMPLETED, baremetalv1.OrderState_ORDER_STATE_CANCELLED,
				baremetalv1.OrderState_ORDER_STATE_DECLINED, baremetalv1.OrderState_ORDER_STATE_EXPIRED:
				return refuse("nothing was changed: order %s is already %s, so there is nothing left to cancel", order.GetReference(), strings.ToLower(output.EnumName(order.GetState())))
			}
			if amount := order.GetPrepaymentTotalMinor(); amount > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "The advance payment of this order is %s before tax. What you paid of it goes back to your wallet.\n",
					output.Money(amount, order.GetCurrency()))
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Cancel order %s for %s?", order.GetReference(), orderServers(order))); err != nil {
				return err
			}
			resp, err := invoke(cmd, client.CancelBareMetalOrder, &baremetalv1.CancelBareMetalOrderRequest{
				Name: name, ExpectedVersion: order.GetVersion(), IdempotencyKey: newRequestID(),
			})
			if err != nil {
				return unknownOr(err, "the order was cancelled", "metalhost baremetal orders get "+lastSegment(name))
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}
	cancel.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")

	var payYes bool
	pay := &cobra.Command{
		Use:   "pay ORDER",
		Short: "Try an order's advance payment again now, after adding funds",
		Long: `Try an order's advance payment again now, after adding funds to the wallet. The amount is shown
first, and you are asked before it is paid.`,
		Args: cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			name := qualifyName(args[0], orderPrefix)
			got, err := client.GetBareMetalOrder(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalOrderRequest{Name: name}))
			if err != nil {
				return err
			}
			if due := got.Msg.GetOrder(); due.GetState() == baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY {
				fmt.Fprintf(cmd.ErrOrStderr(), "The advance payment of order %s is %s before tax. It is taken from your wallet. If the wallet has too little and tops itself up, your card is charged.\n",
					defaultString(due.GetReference(), lastSegment(name)), output.Money(due.GetPrepaymentTotalMinor(), due.GetCurrency()))
				if err := confirm(cmd, payYes, "Pay it now?"); err != nil {
					return err
				}
			}
			resp, err := client.RetryBareMetalOrderPayment(cmd.Context(), connect.NewRequest(&baremetalv1.RetryBareMetalOrderPaymentRequest{Name: name}))
			if err != nil {
				return unknownOr(err, "the payment went through", "metalhost baremetal orders get "+lastSegment(name))
			}
			order := resp.Msg.GetOrder()
			if err := cc.write(order); err != nil {
				return err
			}
			// A payment that could not be taken is not an error of the request: the order says so.
			if text := unpaidText(order); text != "" {
				return &exitError{code: exitGeneric, message: "the order is not paid: " + text}
			}
			return nil
		}),
	}

	pay.Flags().BoolVar(&payYes, "yes", false, "pay without asking")

	cmd.AddCommand(list, get, cancel, bmCancelServerCommand(opts), pay)
	return cmd
}

func bmCancelServerCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "cancel-server ORDER SERVER",
		Short: "Cancel one server of a confirmed order because it is late",
		Long: `Cancel one server of a confirmed order because it is late. The other servers of the order are
delivered as before.

What you paid in advance for the server goes back to your wallet.
"metalhost baremetal orders cancel ORDER" shows from which date a server can be cancelled.`,
		Args:    cobra.ExactArgs(2),
		Example: examples(`  metalhost baremetal orders cancel-server ORDER web-1`),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			name := qualifyName(args[0], orderPrefix)
			got, err := client.GetBareMetalOrder(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalOrderRequest{Name: name}))
			if err != nil {
				return err
			}
			order := got.Msg.GetOrder()
			line, err := lateServer(order, qualifyName(args[1], serverPrefix), time.Now())
			if err != nil {
				return err
			}
			server := lastSegment(line.GetServer().GetName())
			if amount := line.GetPrepaymentMinor(); amount > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "The advance payment for %s is %s before tax. What you paid of it goes back to your wallet.\n",
					server, output.Money(amount, order.GetCurrency()))
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Cancel %s of order %s?", server, order.GetReference())); err != nil {
				return err
			}
			resp, err := invoke(cmd, client.CancelDelayedBareMetalServer, &baremetalv1.CancelDelayedBareMetalServerRequest{
				OrderName: name, LineId: line.GetId(), ExpectedVersion: line.GetVersion(), IdempotencyKey: newRequestID(),
			})
			if err != nil {
				return unknownOr(err, server+" was cancelled", "metalhost baremetal orders get "+lastSegment(name))
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}

// lateServer is the server of an order that can be cancelled now because it is late, or why there is
// none.
func lateServer(order *baremetalv1.BareMetalOrder, name string, now time.Time) (*baremetalv1.BareMetalOrderLine, error) {
	switch order.GetState() {
	case baremetalv1.OrderState_ORDER_STATE_AWAITING_REVIEW, baremetalv1.OrderState_ORDER_STATE_SIGN_AND_PAY:
		return nil, refuse("nothing was cancelled: order %s is not confirmed yet, so it is cancelled as a whole. Use `metalhost baremetal orders cancel %s`", order.GetReference(), lastSegment(order.GetName()))
	}
	for _, l := range order.GetLines() {
		if l.GetServer().GetName() != name {
			continue
		}
		from, ok := cancelLateFrom(l)
		switch {
		case !ok:
			return nil, refuse("nothing was cancelled: %s is in state %s and cannot be cancelled now. Contact support if you need help with it", lastSegment(name), output.EnumName(l.GetState()))
		case now.Before(from):
			return nil, refuse("nothing was cancelled: %s can be cancelled from %s (00:00 UTC), if it has not been delivered by then", lastSegment(name), from.Format(time.DateOnly))
		}
		return l, nil
	}
	return nil, refuse("nothing was cancelled: order %s has no server %s. It is for %s", order.GetReference(), lastSegment(name), orderServers(order))
}

// cancelLateFrom is when a server of a confirmed order can be cancelled for being late, and false when
// it cannot be. While a server is being installed it cannot; one that is installed and waits for a
// check of its network still has that state.
func cancelLateFrom(l *baremetalv1.BareMetalOrderLine) (time.Time, bool) {
	from := l.GetCancelAllowedFromUnix()
	switch l.GetState() {
	case baremetalv1.OrderLineState_ORDER_LINE_STATE_WAITING_FOR_HOST, baremetalv1.OrderLineState_ORDER_LINE_STATE_INSTALL_FAILED,
		baremetalv1.OrderLineState_ORDER_LINE_STATE_TESTING:
		return time.Unix(from, 0).UTC(), from > 0
	case baremetalv1.OrderLineState_ORDER_LINE_STATE_INSTALLING:
		return time.Unix(from, 0).UTC(), from > 0 && l.GetAwaitingNetworkCheck()
	}
	return time.Time{}, false
}

// refuseConfirmed answers a customer who wants to cancel a confirmed order: what can still be
// cancelled are its servers that are late.
func refuseConfirmed(order *baremetalv1.BareMetalOrder) error {
	var late []string
	for _, l := range order.GetLines() {
		if from, ok := cancelLateFrom(l); ok {
			late = append(late, fmt.Sprintf("%s, with a full refund from %s (00:00 UTC), if it has not been delivered by then",
				lastSegment(l.GetServer().GetName()), from.Format(time.DateOnly)))
		}
	}
	if len(late) == 0 {
		return refuse("order %s is confirmed, so it can no longer be cancelled. Contact support if you need help with it", order.GetReference())
	}
	return refuse("order %s is confirmed, so it can no longer be cancelled as a whole. You can still cancel a late server with `metalhost baremetal orders cancel-server %s SERVER`:\n%s",
		order.GetReference(), lastSegment(order.GetName()), bullets(late))
}

// unknownOr is err, or when the change may have been made anyway, where to look before trying again.
func unknownOr(err error, change, check string) error {
	if !outcomeUnknown(err) {
		return err
	}
	return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf(
		"we do not know whether %s (%s).\nCheck with `%s` before you try again.", change, errorText(err), check)}
}

// orderServers names the servers of an order by what the customer called them.
func orderServers(o *baremetalv1.BareMetalOrder) string {
	var names []string
	for _, l := range o.GetLines() {
		name := l.GetServer().GetName()
		if name == "" {
			name = l.GetLeaseName()
		}
		if name != "" {
			names = append(names, lastSegment(name))
		}
	}
	if len(names) == 0 {
		return "-"
	}
	if len(names) > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
	}
	return strings.Join(names, ", ")
}

// nextStep is what an order waits for, or "-".
func nextStep(o *baremetalv1.BareMetalOrder) string {
	switch o.GetNextAction() {
	case baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_UNSPECIFIED, baremetalv1.OrderNextAction_ORDER_NEXT_ACTION_NONE:
		return "-"
	}
	step := strings.ToLower(strings.ReplaceAll(output.EnumName(o.GetNextAction()), "_", " "))
	if o.GetNextActor() == baremetalv1.OrderNextActor_ORDER_NEXT_ACTOR_CUSTOMER {
		return "you: " + step
	}
	return step
}

// --- Quotes and saved prices --------------------------------------------------------------

func bmQuotesCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "quotes", Short: "Quotes we sent you (accept them in the web app)"}

	var pages pageFlags
	list := &cobra.Command{
		Use:   "list",
		Short: "List the organization's quotes",
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			org, err := requireOrgName(cc)
			if err != nil {
				return err
			}
			return doList(cmd, cc, client.ListBareMetalQuotes, &baremetalv1.ListBareMetalQuotesRequest{
				OrganizationName: org, PageSize: effectivePageSize(pages), PageToken: pages.pageToken,
			}, pages.all)
		}),
	}
	addPageFlags(list, &pages)

	get := &cobra.Command{
		Use:   "get QUOTE",
		Short: "Show a quote, and where to accept it or what stops that",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			resp, err := client.GetBareMetalQuote(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalQuoteRequest{Name: qualifyName(args[0], quotePrefix)}))
			if err != nil {
				return err
			}
			quote := resp.Msg.GetQuote()
			if err := cc.write(quote); err != nil {
				return err
			}
			if lines := quoteStock(quote); len(lines) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nNot all servers of a line are available at the same time:\n%s\n", bullets(lines))
			}
			for _, l := range quote.GetLines() {
				if quote.GetState() == baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_SENT && l.GetRemoteConsole() == baremetalv1.RemoteConsole_REMOTE_CONSOLE_NONE {
					fmt.Fprintf(cmd.ErrOrStderr(), "\nRemote console of %s: %s\n", l.GetSkuDisplayName(), noRemoteConsole)
				}
			}
			if text := quoteAcceptance(cmd, client, cc.profile.Endpoint, quote); text != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "\n%s\n", text)
			}
			return nil
		}),
	}
	cmd.AddCommand(list, get)
	return cmd
}

// quoteStock says how the servers of a line are available when that is not the same for all of them.
// The table shows only the first one.
func quoteStock(quote *baremetalv1.BareMetalQuote) []string {
	if quote.GetState() != baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_SENT {
		return nil
	}
	var out []string
	for _, l := range quote.GetLines() {
		var parts []string
		if n := l.GetInStockQuantity(); n > 0 {
			parts = append(parts, fmt.Sprintf("%d in stock", n))
		}
		if n := l.GetQuantity() - l.GetInStockQuantity() - l.GetUnavailableQuantity(); n > 0 {
			parts = append(parts, fmt.Sprintf("%d in about %d business days", n, l.GetLaterEtaBusinessDays()))
		}
		if n := l.GetUnavailableQuantity(); n > 0 {
			parts = append(parts, fmt.Sprintf("%d cannot be ordered now", n))
		}
		if len(parts) > 1 {
			out = append(out, fmt.Sprintf("Line %d, %d of %s: %s", l.GetLineNo(), l.GetQuantity(), l.GetSkuDisplayName(), strings.Join(parts, ", ")))
		}
	}
	return out
}

// quoteAcceptance says where an open quote is accepted, or what stops that now. A quote holds no
// servers, and the account may not be ready to pay, so an open one can still be refused.
func quoteAcceptance(cmd *cobra.Command, client baremetalv1connect.BareMetalOrderServiceClient, endpoint string, quote *baremetalv1.BareMetalQuote) string {
	if quote.GetState() != baremetalv1.BareMetalQuoteState_BARE_METAL_QUOTE_STATE_SENT {
		return ""
	}
	page := appPage(endpoint, quote.GetOrganizationName(), "orders/quotes/"+lastSegment(quote.GetName()))
	see := ""
	if page != "" {
		see = "\nIts page in the web app is " + page
	}
	resp, err := client.PreviewBareMetalQuoteAcceptance(cmd.Context(), connect.NewRequest(&baremetalv1.PreviewBareMetalQuoteAcceptanceRequest{Name: quote.GetName()}))
	if err != nil {
		return fmt.Sprintf("We could not check whether the quote can be accepted now (%s).", errorText(err)) + see
	}
	if problems := blockerTexts(resp.Msg.GetBlockers()); len(problems) > 0 {
		return "The quote cannot be accepted yet:\n" + bullets(problems) + see
	}
	if page == "" {
		return ""
	}
	return "Accept it at " + page
}

// appPage is the address of an organization's page in the web app, or "" when the app's address is
// not known.
func appPage(endpoint, organization, path string) string {
	app, err := webApp(endpoint)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s/o/%s/%s", app, lastSegment(organization), path)
}

// savedPriceState says whether a saved price can still be ordered. The API sends no state for one.
func savedPriceState(p *baremetalv1.BareMetalBuildQuote) string {
	switch {
	case p.GetOrderName() != "":
		return "ORDERED"
	case time.Now().Unix() >= p.GetValidUntilUnix():
		return "EXPIRED"
	default:
		return "OPEN"
	}
}

func bmSavedPricesCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "saved-prices", Short: "Servers you configured and saved at a held price"}

	var pages pageFlags
	var closed bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List the organization's saved prices that can still be ordered",
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			org, err := requireOrgName(cc)
			if err != nil {
				return err
			}
			page, err := invokeList(cmd, client.ListBareMetalBuildQuotes, &baremetalv1.ListBareMetalBuildQuotesRequest{
				OrganizationName: org, IncludeClosed: closed, PageSize: effectivePageSize(pages), PageToken: pages.pageToken,
			}, pages.all)
			if err != nil {
				return err
			}
			var rows [][]string
			for _, p := range page.(*baremetalv1.ListBareMetalBuildQuotesResponse).GetQuotes() {
				rows = append(rows, []string{
					p.GetReference(), lastSegment(p.GetName()), savedPriceState(p), p.GetSkuDisplayName(), termText(p.GetTermMonths()),
					output.Money(p.GetPrice().GetMonthlyTotalMinor(), p.GetPrice().GetCurrency()), output.When(p.GetValidUntilUnix()), lastSegment(p.GetOrderName()),
				})
			}
			return cc.writeRows(page, []string{"REFERENCE", "NAME", "STATE", "SERVER", "CONTRACT", "MONTHLY", "VALID UNTIL", "ORDER"}, rows)
		}),
	}
	addPageFlags(list, &pages)
	list.Flags().BoolVar(&closed, "include-closed", false, "also those that expired or were ordered")

	get := &cobra.Command{
		Use:   "get SAVED-PRICE",
		Short: "Show a saved price: the parts, what it costs and until when it holds",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			resp, err := invoke(cmd, client.GetBareMetalBuildQuote, &baremetalv1.GetBareMetalBuildQuoteRequest{Name: qualifyName(args[0], savedPricePrefix)})
			if err != nil {
				return err
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}

	var yes bool
	remove := &cobra.Command{
		Use:   "delete SAVED-PRICE",
		Short: "Delete a saved price that was not ordered",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalOrderClient, func(cmd *cobra.Command, args []string, cc *commandContext, client baremetalv1connect.BareMetalOrderServiceClient) error {
			name := qualifyName(args[0], savedPricePrefix)
			if err := confirmDestructive(cmd, yes, "Delete saved price", name); err != nil {
				return err
			}
			if _, err := invoke(cmd, client.DeleteBareMetalBuildQuote, &baremetalv1.DeleteBareMetalBuildQuoteRequest{Name: name}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted %s\n", name)
			return nil
		}),
	}
	remove.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	cmd.AddCommand(list, get, remove)
	return cmd
}
