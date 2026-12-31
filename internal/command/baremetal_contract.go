package command

import (
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/output"
	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1"
	baremetalv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1/baremetalv1connect"
	invoicingv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1"
	invoicingv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1/invoicingv1connect"
)

// The contract a server ordered from the catalog runs under, its handover, and its invoices.

const (
	contractPrefix = "bare-metal-commitments/"
	invoicePrefix  = "invoices/"
)

type contractClient = baremetalv1connect.BareMetalContractServiceClient

// contractOf reads a contract by its server (NAME or bare-metal-instances/NAME) or by its own name,
// in full or as `contract list` shows it.
func contractOf(cmd *cobra.Command, client contractClient, arg string) (*baremetalv1.BareMetalCommitment, error) {
	read := func(req *baremetalv1.GetBareMetalCommitmentRequest) (*baremetalv1.BareMetalCommitment, error) {
		resp, err := client.GetBareMetalCommitment(cmd.Context(), connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetCommitment(), nil
	}
	byName := &baremetalv1.GetBareMetalCommitmentRequest{Target: &baremetalv1.GetBareMetalCommitmentRequest_Name{Name: qualifyName(arg, contractPrefix)}}
	if strings.HasPrefix(arg, contractPrefix) {
		return read(byName)
	}
	contract, err := read(&baremetalv1.GetBareMetalCommitmentRequest{Target: &baremetalv1.GetBareMetalCommitmentRequest_LeaseName{LeaseName: qualifyName(arg, serverPrefix)}})
	if connect.CodeOf(err) == connect.CodeNotFound && !strings.Contains(arg, "/") {
		if named, nameErr := read(byName); nameErr == nil {
			return named, nil
		}
	}
	return contract, err
}

// contractTitle names a contract by its server, or by itself when it has none.
func contractTitle(c *baremetalv1.BareMetalCommitment) string {
	if c.GetLeaseName() == "" {
		return "the contract " + c.GetName()
	}
	return "the contract of " + lastSegment(c.GetLeaseName())
}

func bmContractCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "contract", Aliases: []string{"contracts"}, Short: "See and end the contracts of your servers"}

	var pages pageFlags
	list := &cobra.Command{
		Use:   "list",
		Short: "List the organization's server contracts",
		RunE: withClient(opts, (*commandContext).bareMetalContractClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client contractClient) error {
			org, err := requireOrgName(cc)
			if err != nil {
				return err
			}
			return doList(cmd, cc, client.ListBareMetalCommitments, &baremetalv1.ListBareMetalCommitmentsRequest{
				OrganizationName: org, PageSize: effectivePageSize(pages), PageToken: pages.pageToken,
			}, pages.all)
		}),
	}
	addPageFlags(list, &pages)

	get := &cobra.Command{
		Use:   "get SERVER",
		Short: "Show a server's contract: term, price, renewal and what is still owed",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalContractClient, func(cmd *cobra.Command, args []string, cc *commandContext, client contractClient) error {
			contract, err := contractOf(cmd, client, args[0])
			if err != nil {
				return err
			}
			return cc.write(contract)
		}),
	}

	var schedulePages pageFlags
	schedule := &cobra.Command{
		Use:   "schedule SERVER",
		Short: "List a contract's past and coming charges",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalContractClient, func(cmd *cobra.Command, args []string, cc *commandContext, client contractClient) error {
			contract, err := contractOf(cmd, client, args[0])
			if err != nil {
				return err
			}
			return doList(cmd, cc, client.ListBareMetalScheduleLines, &baremetalv1.ListBareMetalScheduleLinesRequest{
				CommitmentName: contract.GetName(), PageSize: effectivePageSize(schedulePages), PageToken: schedulePages.pageToken,
			}, schedulePages.all)
		}),
	}
	addPageFlags(schedule, &schedulePages)

	var keepYes bool
	keep := &cobra.Command{
		Use:   "keep SERVER",
		Short: "Take back an end that has not happened yet: the server and its charges continue",
		Long: `Take back an end that has not happened yet. The server and its charges then continue.

The price and how the contract goes on are shown first. A contract that renews for 12 months does
so again. When the last day to give notice has passed, the new term can no longer be avoided
without owing what remains of it.`,
		Args: cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalContractClient, func(cmd *cobra.Command, args []string, cc *commandContext, client contractClient) error {
			contract, err := contractOf(cmd, client, args[0])
			if err != nil {
				return err
			}
			server := lastSegment(contract.GetLeaseName())
			if contract.GetState() != baremetalv1.CommitmentState_COMMITMENT_STATE_ENDING {
				return refuse("nothing was changed: %s has no coming end to take back", contractTitle(contract))
			}
			switch contract.GetEndKind() {
			case baremetalv1.EndKind_END_KIND_AT_TERM_END, baremetalv1.EndKind_END_KIND_MONTH_END:
			default:
				return refuse("nothing was changed: the contract of %s ends on %s, and that end was set by Metalhost, not by notice from you. It cannot be taken back here. Contact support if you want to keep the server",
					server, contract.GetEndEffectiveDate())
			}
			today := time.Now().UTC().Format(time.DateOnly)
			if err := output.WritePairs(cmd.ErrOrStderr(), keepSummary(server, today, contract)); err != nil {
				return err
			}
			fmt.Fprintln(cmd.ErrOrStderr())
			question := fmt.Sprintf("Keep %s at %s a month before tax", server, output.Money(contract.GetMonthlyPriceMinor(), contract.GetCurrency()))
			if noticePassed(contract, today) {
				question += fmt.Sprintf(", for 12 more months from %s", contract.GetTermEndDate())
			}
			if err := confirm(cmd, keepYes, question+"?"); err != nil {
				return err
			}
			resp, err := invoke(cmd, client.CancelEndBareMetalService, &baremetalv1.CancelEndBareMetalServiceRequest{
				CommitmentName: contract.GetName(), ExpectedVersion: contract.GetVersion(),
			})
			if err != nil {
				return unknownOr(err, "the end was taken back", "metalhost baremetal contract get "+contract.GetName())
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}
	keep.Flags().BoolVar(&keepYes, "yes", false, "skip the interactive confirmation prompt")

	cmd.AddCommand(list, get, schedule, bmContractEndCommand(opts), keep)
	return cmd
}

// noticePassed reports a contract that renews for 12 months and whose last day to give notice is over:
// without an end already set, the next term can no longer be avoided. Dates are UTC, YYYY-MM-DD.
func noticePassed(c *baremetalv1.BareMetalCommitment, today string) bool {
	return c.GetNoticeDeadlineDate() != "" && today > c.GetNoticeDeadlineDate()
}

// keepSummary is what a customer who takes back the end of a contract goes on with.
func keepSummary(server, today string, c *baremetalv1.BareMetalCommitment) [][2]string {
	var then string
	switch {
	case c.GetMonthToMonth():
		then = "it continues month to month"
	case noticePassed(c, today):
		then = fmt.Sprintf("it renews for 12 months on %s. The last day to give notice for that was %s, so ending the new term early leaves what remains of it owed",
			c.GetTermEndDate(), c.GetNoticeDeadlineDate())
	case c.GetNoticeDeadlineDate() != "":
		then = fmt.Sprintf("it renews for 12 months on %s, unless you end it again by %s", c.GetTermEndDate(), c.GetNoticeDeadlineDate())
	default:
		then = fmt.Sprintf("its term runs to %s and then continues month to month", c.GetTermEndDate())
	}
	return [][2]string{
		{"Server", server},
		{"Monthly price", output.Money(c.GetMonthlyPriceMinor(), c.GetCurrency()) + " before tax"},
		{"Now ends on", c.GetEndEffectiveDate()},
		{"If you keep it", then},
	}
}

func bmContractEndCommand(opts *rootOptions) *cobra.Command {
	var now, yes bool
	var acknowledged int64
	cmd := &cobra.Command{
		Use:   "end SERVER",
		Short: "End a server's contract at the earliest date with no extra charge, or now",
		Long: `End a server's contract.

By default the service ends at the earliest date that costs nothing extra, and the server is
yours until then. With --now it ends at once: the server is powered off and disconnected, and
what remains of the contract may still be owed.

The date, what is owed and what happens to an advance payment and to the data are shown first,
and nothing is ended before you answer the question.

A script answers it with --yes. When an amount is owed, --yes alone ends nothing: the script
also has to state exactly that amount with --acknowledge-amount-minor. What of an advance payment
is not refunded is shown in both cases, but does not have to be stated.`,
		Args: cobra.ExactArgs(1),
		Example: examples(`
  metalhost baremetal contract end web-1
  metalhost baremetal contract end web-1 --now
  metalhost baremetal contract end web-1 --now --yes --acknowledge-amount-minor AMOUNT_CENTS`),
		RunE: withClient(opts, (*commandContext).bareMetalContractClient, func(cmd *cobra.Command, args []string, cc *commandContext, client contractClient) error {
			contract, err := contractOf(cmd, client, args[0])
			if err != nil {
				return err
			}
			server := lastSegment(contract.GetLeaseName())
			switch contract.GetState() {
			case baremetalv1.CommitmentState_COMMITMENT_STATE_NOT_STARTED, baremetalv1.CommitmentState_COMMITMENT_STATE_ENDED,
				baremetalv1.CommitmentState_COMMITMENT_STATE_CANCELLED:
				return refuse("nothing was changed: %s is in state %s, and only a running contract can be ended", contractTitle(contract), output.EnumName(contract.GetState()))
			}
			timing := baremetalv1.EndTiming_END_TIMING_EARLIEST_WITHOUT_EXTRA_CHARGE
			if now {
				timing = baremetalv1.EndTiming_END_TIMING_NOW
			} else if contract.GetState() == baremetalv1.CommitmentState_COMMITMENT_STATE_ENDING {
				// The server takes no second notice, and once the last day for one has passed it would answer
				// that this contract renews.
				return refuse("nothing was changed: the contract of %s already ends on %s. %s", server, contract.GetEndEffectiveDate(), seeEndNow(server, contract))
			}
			preview, err := client.PreviewEndBareMetalService(cmd.Context(), connect.NewRequest(&baremetalv1.PreviewEndBareMetalServiceRequest{
				CommitmentName: contract.GetName(), Timing: timing,
			}))
			if err != nil {
				return lateNotice(err, server, contract)
			}
			p := preview.Msg
			owed := output.Money(p.GetAmountOwedMinor(), p.GetCurrency())
			if err := output.WritePairs(cmd.ErrOrStderr(), endSummary(server, now, p)); err != nil {
				return err
			}
			fmt.Fprintln(cmd.ErrOrStderr())

			stated := cmd.Flags().Changed("acknowledge-amount-minor")
			switch {
			case stated && acknowledged != p.GetAmountOwedMinor():
				return refuse("nothing was ended: the amount owed is %s, not the %s stated with --acknowledge-amount-minor", owed, output.Money(acknowledged, p.GetCurrency()))
			case !stated && p.GetAmountOwedMinor() > 0 && (yes || !stdinIsTerminal(cmd)):
				return refuse("nothing was ended: ending %s now leaves %s owed before tax. To end it without the question, use --yes together with --acknowledge-amount-minor %d", server, owed, p.GetAmountOwedMinor())
			}
			question := fmt.Sprintf("End the service for %s on %s", server, p.GetEffectiveDate())
			if now {
				question = fmt.Sprintf("End the service for %s now", server)
			}
			if p.GetAmountOwedMinor() > 0 {
				question += fmt.Sprintf(" and owe %s before tax", owed)
			}
			if v := p.GetPrepaymentRetainedMinor(); v > 0 {
				question += fmt.Sprintf(" and give up %s of the advance payment", output.Money(v, p.GetCurrency()))
			}
			if err := confirm(cmd, yes, question+"?"); err != nil {
				return err
			}

			resp, err := invoke(cmd, client.EndBareMetalService, &baremetalv1.EndBareMetalServiceRequest{
				CommitmentName: contract.GetName(), Timing: timing, ExpectedVersion: p.GetVersion(),
				AcknowledgedAmountMinor: p.GetAmountOwedMinor(), IdempotencyKey: newRequestID(),
			})
			if err != nil {
				// By its own name: a contract that has ended is no longer found by its server.
				return unknownOr(lateNotice(err, server, contract), "the service was ended", "metalhost baremetal contract get "+contract.GetName())
			}
			return cc.write(resp)
		}),
	}
	cmd.Flags().BoolVar(&now, "now", false, "end at once: the server is powered off, and what remains of the contract may be owed")
	cmd.Flags().Int64Var(&acknowledged, "acknowledge-amount-minor", 0, "amount in cents you accept to owe; refused unless it is exactly what ending costs")
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt (needs --acknowledge-amount-minor when an amount is owed)")
	return cmd
}

// seeEndNow says how to end a contract before its date. The API refuses that to the customer of a
// server that Metalhost manages.
func seeEndNow(server string, c *baremetalv1.BareMetalCommitment) string {
	if c.GetProviderManaged() {
		return "Metalhost manages this server, so it cannot be ended at once from here. Contact support if it has to end sooner"
	}
	return fmt.Sprintf("To see what ending it now would leave owed, run `metalhost baremetal contract end %s --now`; it asks before it ends anything", server)
}

// lateNotice explains a notice that came after the last day for it: the contract renews, and when and
// how it can still end. The server's own message speaks of an amount that only --now shows.
func lateNotice(err error, server string, c *baremetalv1.BareMetalCommitment) error {
	info, _ := errorInfoOf(err)
	if info.Reason != "NOTICE_PERIOD_PASSED" {
		return err
	}
	text := fmt.Sprintf("nothing was ended: it is too late to give notice for the end of this term, so the contract of %s renews for 12 months on %s (%s).\n", server, c.GetTermEndDate(), info.Reason)
	if next := info.Metadata["next_end_date"]; next != "" {
		text += fmt.Sprintf("The next date it can end without an extra charge is %s. Give notice for that after it has renewed.\n", next)
	}
	return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: text + seeEndNow(server, c)}
}

func endSummary(server string, now bool, p *baremetalv1.PreviewEndBareMetalServiceResponse) [][2]string {
	money := func(minor int64) string { return output.Money(minor, p.GetCurrency()) }
	ends := p.GetEffectiveDate() + " at 00:00 UTC"
	if now {
		ends = "as soon as you confirm"
	}
	owed := "nothing extra"
	if p.GetAmountOwedMinor() > 0 {
		owed = money(p.GetAmountOwedMinor()) + " before tax"
	}
	pairs := [][2]string{{"Server", server}, {"Service ends", ends}, {"You owe", owed}}
	if v := p.GetPrepaymentAppliedMinor(); v > 0 {
		pairs = append(pairs, [2]string{"Advance payment used", money(v)})
	}
	if v := p.GetPrepaymentRefundMinor(); v > 0 {
		pairs = append(pairs, [2]string{"Refunded to your wallet", money(v) + " when the service ends"})
	}
	if v := p.GetPrepaymentRetainedMinor(); v > 0 {
		pairs = append(pairs, [2]string{"Advance payment not refunded", money(v)})
	}
	if v := p.GetNoticeDeadlineDate(); v != "" {
		pairs = append(pairs, [2]string{"Last day to give notice", v})
	}
	// The server's words, mostly about the data.
	if v := p.GetDataStatement(); v != "" {
		pairs = append(pairs, [2]string{"What happens", v})
	}
	return pairs
}

func bmAutorenewOffCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "autorenew-off SERVER",
		Short: "Turn off automatic renewal of a prepaid server without a contract",
		Long: `Turn off automatic renewal of a prepaid server without a contract. It cannot be turned back
on. When the prepaid term ends, the server is billed by the hour until you release it with
"metalhost baremetal release NAME".`,
		Args: cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalContractClient, func(cmd *cobra.Command, args []string, cc *commandContext, client contractClient) error {
			name := qualifyName(args[0], serverPrefix)
			if err := confirm(cmd, yes, fmt.Sprintf("Turn off automatic renewal of %s? It cannot be turned back on, and the server is billed by the hour once its prepaid term ends.", lastSegment(name))); err != nil {
				return err
			}
			resp, err := client.SetBareMetalAutorenew(cmd.Context(), connect.NewRequest(&baremetalv1.SetBareMetalAutorenewRequest{LeaseName: name}))
			if err != nil {
				return err
			}
			if !cc.tableFormat() {
				return cc.write(resp.Msg)
			}
			text := fmt.Sprintf("Automatic renewal of %s is off.", lastSegment(name))
			if resp.Msg.GetNextTermAlreadyCharged() {
				text += " The next term was already charged and is included in the date below."
			}
			text += fmt.Sprintf("\nIt stays prepaid until %s. From then on it is billed by the hour until you release it.", resp.Msg.GetTermEndDate())
			fmt.Fprintln(cmd.OutOrStdout(), text)
			return nil
		}),
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}

// --- Handover -----------------------------------------------------------------------------

type handoverClient = baremetalv1connect.BareMetalHandoverServiceClient

func bmHandoverCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "handover", Short: "Check, accept or report a problem with a server we handed over"}

	get := &cobra.Command{
		Use:   "get SERVER",
		Short: "Show a server's test results, and until when you can accept it or report a problem",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalHandoverClient, func(cmd *cobra.Command, args []string, cc *commandContext, client handoverClient) error {
			resp, err := invoke(cmd, client.GetBareMetalHandover, &baremetalv1.GetBareMetalHandoverRequest{LeaseName: qualifyName(args[0], serverPrefix)})
			if err != nil {
				return err
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}

	var yes bool
	accept := &cobra.Command{
		Use:   "accept SERVER",
		Short: "Accept a server ordered with a signed order form (its contract term and billing start)",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).bareMetalHandoverClient, func(cmd *cobra.Command, args []string, cc *commandContext, client handoverClient) error {
			name := qualifyName(args[0], serverPrefix)
			got, err := client.GetBareMetalHandover(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalHandoverRequest{LeaseName: name}))
			if err != nil {
				return err
			}
			handover := got.Msg.GetHandover()
			if handover.GetAcceptedAtUnix() > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s was already accepted.\n", lastSegment(name))
				return cc.write(handover)
			}
			if !handover.GetCanAccept() {
				return refuse("%s cannot be accepted now: it is not ready yet, or its contract starts by itself. See `metalhost baremetal handover get %s`", lastSegment(name), lastSegment(name))
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Accept %s? Its contract term and billing start today.", lastSegment(name))); err != nil {
				return err
			}
			resp, err := invoke(cmd, client.AcceptBareMetalServer, &baremetalv1.AcceptBareMetalServerRequest{
				LeaseName: name, ExpectedReadyNoticeCount: handover.GetReadyNoticeCount(),
			})
			if err != nil {
				return unknownOr(err, "the server was accepted", "metalhost baremetal handover get "+lastSegment(name))
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}
	accept.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")

	var category, description string
	report := &cobra.Command{
		Use:   "report SERVER",
		Short: "Report that a server is not as ordered",
		Args:  cobra.ExactArgs(1),
		Example: examples(`
  metalhost baremetal handover report web-1 --category not-reachable --description "No answer on SSH since it was handed over"`),
		RunE: withClient(opts, (*commandContext).bareMetalHandoverClient, func(cmd *cobra.Command, args []string, cc *commandContext, client handoverClient) error {
			kind, err := parseHandoverProblem(category)
			if err != nil {
				return err
			}
			name := qualifyName(args[0], serverPrefix)
			resp, err := invoke(cmd, client.ReportBareMetalHandoverProblem, &baremetalv1.ReportBareMetalHandoverProblemRequest{
				LeaseName: name, Category: kind, Description: description,
			})
			if err != nil {
				return unknownOr(err, "the problem was reported", "metalhost baremetal handover get "+lastSegment(name))
			}
			return cc.write(unwrapSingleResource(resp))
		}),
	}
	report.Flags().StringVar(&category, "category", "", "hardware-mismatch, not-reachable, performance or other (required)")
	report.Flags().StringVar(&description, "description", "", "what is wrong (required)")
	_ = report.MarkFlagRequired("category")
	_ = report.MarkFlagRequired("description")

	cmd.AddCommand(get, accept, report)
	return cmd
}

func parseHandoverProblem(raw string) (baremetalv1.HandoverProblemCategory, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "hardware-mismatch":
		return baremetalv1.HandoverProblemCategory_HANDOVER_PROBLEM_CATEGORY_HARDWARE_MISMATCH, nil
	case "not-reachable":
		return baremetalv1.HandoverProblemCategory_HANDOVER_PROBLEM_CATEGORY_NOT_REACHABLE, nil
	case "performance":
		return baremetalv1.HandoverProblemCategory_HANDOVER_PROBLEM_CATEGORY_PERFORMANCE, nil
	case "other":
		return baremetalv1.HandoverProblemCategory_HANDOVER_PROBLEM_CATEGORY_OTHER, nil
	default:
		return 0, refuse("invalid --category %q: want hardware-mismatch, not-reachable, performance or other", raw)
	}
}

// --- Invoices -----------------------------------------------------------------------------

type invoicingClient = invoicingv1connect.InvoicingServiceClient

func bmInvoicesCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "invoices", Short: "Invoices of your server contracts (usage statements are under wallet invoice)"}

	var pages pageFlags
	var unpaid bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List the organization's server invoices",
		RunE: withClient(opts, (*commandContext).invoicingClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client invoicingClient) error {
			org, err := requireOrgName(cc)
			if err != nil {
				return err
			}
			return doList(cmd, cc, client.ListInvoices, &invoicingv1.ListInvoicesRequest{
				OrganizationName: org, UnpaidOnly: unpaid, PageSize: effectivePageSize(pages), PageToken: pages.pageToken,
			}, pages.all)
		}),
	}
	addPageFlags(list, &pages)
	list.Flags().BoolVar(&unpaid, "unpaid", false, "only invoices that still have an amount due")

	get := &cobra.Command{
		Use:   "get INVOICE",
		Short: "Show an invoice, its lines and how to pay it",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).invoicingClient, func(cmd *cobra.Command, args []string, cc *commandContext, client invoicingClient) error {
			resp, err := client.GetInvoice(cmd.Context(), connect.NewRequest(&invoicingv1.GetInvoiceRequest{Name: qualifyName(args[0], invoicePrefix)}))
			if err != nil {
				return err
			}
			invoice := resp.Msg.GetInvoice()
			approve := false
			if p := invoice.GetActivePayment(); p != nil {
				approve = p.GetClientSecret() != ""
				// A secret for the payment form of the web app: whoever has it can act on the payment. It does
				// not belong in a terminal or in the log of a script.
				p.ClientSecret, p.StripePaymentMethodId = "", ""
			}
			if err := cc.write(invoice); err != nil {
				return err
			}
			if approve {
				fmt.Fprintln(cmd.ErrOrStderr(), "\nThe card payment of this invoice waits for you to approve it with your bank. Do that on the invoice's page in the web app.")
			}
			return nil
		}),
	}

	pdf := &cobra.Command{
		Use:   "pdf INVOICE",
		Short: "Get a short-lived address to download an invoice as PDF",
		Args:  cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).invoicingClient, func(cmd *cobra.Command, args []string, cc *commandContext, client invoicingClient) error {
			return do(cmd, cc, client.GetInvoicePdfUrl, &invoicingv1.GetInvoicePdfUrlRequest{Name: qualifyName(args[0], invoicePrefix)})
		}),
	}
	cmd.AddCommand(list, get, pdf)
	return cmd
}
