package command

import (
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/output"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
	walletv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1/walletv1connect"
)

// Every organization has one billing account and one wallet, and both are named after it.
const (
	billingAccountPrefix = "billing-accounts/"
	walletPrefix         = "wallets/"
	walletSuffix         = "-usd"
)

func newWalletCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "wallet", Aliases: []string{"billing"}, Short: "Billing accounts, wallets, top-ups, payments, invoices, usage"}
	cmd.AddCommand(newWalletAccountCommand(opts))
	cmd.AddCommand(newWalletBalanceCommand(opts))
	cmd.AddCommand(newWalletGetCommand(opts))
	cmd.AddCommand(newWalletRatesCommand(opts))
	cmd.AddCommand(newWalletTopUpCommand(opts))
	cmd.AddCommand(newWalletPaymentMethodCommand(opts))
	cmd.AddCommand(newWalletAutoRechargeCommand(opts))
	cmd.AddCommand(newWalletAlertsCommand(opts))
	cmd.AddCommand(newWalletInvoiceCommand(opts))
	cmd.AddCommand(newWalletUsageCommand(opts))
	cmd.AddCommand(newWalletForecastCommand(opts))
	return cmd
}

// organizationsInUse is the active organization, or without one every organization the user is a
// member of.
func organizationsInUse(cmd *cobra.Command, cc *commandContext, active string) ([]string, error) {
	if active = strings.TrimSpace(active); active != "" {
		return []string{qualifyName(active, "organizations/")}, nil
	}
	client, err := cc.iamClient()
	if err != nil {
		return nil, err
	}
	resp, err := client.ListMyOrganizations(cmd.Context(), connect.NewRequest(&iamv1.ListMyOrganizationsRequest{}))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, o := range resp.Msg.GetOrganizations() {
		names = append(names, o.GetOrganizationName())
	}
	if len(names) == 0 {
		return nil, refuse("you are not a member of any organization, so you have no billing account and no wallet")
	}
	return names, nil
}

// billingSlug is what the billing account and the wallet are named after when a command was given
// neither: the active organization, or the only one the user is a member of.
func billingSlug(cmd *cobra.Command, cc *commandContext) (string, error) {
	orgs, err := organizationsInUse(cmd, cc, cc.profile.Organization)
	if err != nil {
		return "", err
	}
	if len(orgs) > 1 {
		return "", refuse("you are a member of more than one organization. Choose one with --org:\n%s", bullets(orgs))
	}
	return lastSegment(orgs[0]), nil
}

// billingAccountOr is the given billing account, or the one of the organization in use.
func billingAccountOr(cmd *cobra.Command, cc *commandContext, given string) (string, error) {
	if given = strings.TrimSpace(given); given != "" {
		return given, nil
	}
	slug, err := billingSlug(cmd, cc)
	if err != nil {
		return "", err
	}
	return billingAccountPrefix + slug, nil
}

// statementName completes the ID of an invoice of the wallet with the billing account in use.
func statementName(cmd *cobra.Command, cc *commandContext, typed string) (string, error) {
	if strings.Contains(typed, "/") {
		return typed, nil
	}
	account, err := billingAccountOr(cmd, cc, "")
	if err != nil {
		return "", err
	}
	return account + "/invoices/" + typed, nil
}

// walletOr is the wallet named in args, or the one of the organization in use.
func walletOr(cmd *cobra.Command, cc *commandContext, args []string) (string, error) {
	if len(args) > 0 {
		return args[0], nil
	}
	slug, err := billingSlug(cmd, cc)
	if err != nil {
		return "", err
	}
	return walletName(slug), nil
}

// walletName is what the wallet is called when somebody names it by its organization.
func walletName(name string) string {
	return walletPrefix + strings.TrimSuffix(lastSegment(name), walletSuffix) + walletSuffix
}

// accountMissing and walletMissing say what a billing account or a wallet is called when the given
// one was not found, because most people try the name of their organization first.
func accountMissing(err error, given string) error {
	return missing(err, "billing account", given, billingAccountPrefix+lastSegment(given))
}

func walletMissing(err error, given string) error {
	return missing(err, "wallet", given, walletName(given))
}

func missing(err error, kind, given, usual string) error {
	collection, _, _ := strings.Cut(usual, "/")
	// A name of another kind has no path in the API, so nothing is asked with it.
	otherKind := given != "" && !strings.HasPrefix(given, collection+"/") && connect.CodeOf(err) == connect.CodeInvalidArgument
	if connect.CodeOf(err) != connect.CodeNotFound && !otherKind {
		return err
	}
	message := fmt.Sprintf("the %s %s was not found, or your role in its organization does not include billing", kind, given)
	if given != usual {
		message = fmt.Sprintf("there is no %s %q. Did you mean %s?", kind, given, usual)
	}
	return &exitError{code: exitNotFound, message: message, cause: err}
}

func newWalletAccountCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "account", Aliases: []string{"accounts"}, Short: "Billing accounts"}
	var pages pageFlags
	list := &cobra.Command{Use: "list", Short: "List billing accounts", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		if opts.org != "" {
			return writeOwnBillingAccounts(cmd, ctx, client)
		}
		page, err := invokeList(cmd, client.ListBillingAccounts, &walletv1.ListBillingAccountsRequest{PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
		if connect.CodeOf(err) == connect.CodePermissionDenied {
			// Customers may not list every account there is. Theirs are those of their organizations.
			return writeOwnBillingAccounts(cmd, ctx, client)
		}
		if err != nil {
			return err
		}
		return ctx.write(page)
	}}
	addPageFlags(list, &pages)
	cmd.AddCommand(list)

	cmd.AddCommand(&cobra.Command{Use: "get NAME", Short: "Get a billing account", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.GetBillingAccount(cmd.Context(), connect.NewRequest(&walletv1.GetBillingAccountRequest{Name: args[0]}))
		if err != nil {
			return accountMissing(err, args[0])
		}
		return ctx.write(resp.Msg)
	}})
	return cmd
}

// writeOwnBillingAccounts lists the billing accounts of --org, or of every organization the user is
// a member of.
func writeOwnBillingAccounts(cmd *cobra.Command, cc *commandContext, client walletv1connect.WalletServiceClient) error {
	orgs, err := organizationsInUse(cmd, cc, cc.root.org)
	if err != nil {
		return err
	}
	list := &walletv1.ListBillingAccountsResponse{}
	var hidden []string
	for _, org := range orgs {
		resp, err := client.GetBillingAccount(cmd.Context(), connect.NewRequest(&walletv1.GetBillingAccountRequest{Name: billingAccountPrefix + lastSegment(org)}))
		switch {
		case connect.CodeOf(err) == connect.CodeNotFound:
			hidden = append(hidden, org)
		case err != nil:
			return err
		default:
			list.BillingAccounts = append(list.BillingAccounts, resp.Msg.GetBillingAccount())
		}
	}
	if len(hidden) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "Not shown, because your role there does not include billing:\n%s\n", bullets(hidden))
	}
	return cc.write(list)
}

func newWalletGetCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{Use: "get [WALLET]", Short: "Get a wallet (default: the one of the organization in use)", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		name, err := walletOr(cmd, ctx, args)
		if err != nil {
			return err
		}
		resp, err := client.GetWallet(cmd.Context(), connect.NewRequest(&walletv1.GetWalletRequest{Name: name}))
		if err != nil {
			return walletMissing(err, name)
		}
		return ctx.write(resp.Msg)
	}}
}

func newWalletBalanceCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{Use: "balance [WALLET]", Short: "Show what is left in a wallet (default: the one of the organization in use)", Long: `Show what is left in a wallet.

Usage that was not charged yet, and the tax on it, are already taken off. Promotional credit is
included. It does not pay for bare-metal servers.`, Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		name, err := walletOr(cmd, ctx, args)
		if err != nil {
			return err
		}
		resp, err := client.GetWalletBalance(cmd.Context(), connect.NewRequest(&walletv1.GetWalletBalanceRequest{Name: name}))
		if err != nil {
			return walletMissing(err, name)
		}
		return ctx.write(resp.Msg)
	}}
}

func newWalletRatesCommand(opts *rootOptions) *cobra.Command {
	pages := pageFlags{}
	cmd := &cobra.Command{Use: "rates", Short: "List public meter rates", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListPublicMeterRates, &walletv1.ListPublicMeterRatesRequest{PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(cmd, &pages)
	// The command showed 100 rates before it had these flags.
	pages.pageSize = 100
	cmd.Flags().Lookup("page-size").DefValue = "100"
	return cmd
}

func newWalletTopUpCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "top-up", Aliases: []string{"topup"}, Short: "Add funds to a wallet, and see what was added"}

	var pages pageFlags
	var topUpState string
	list := &cobra.Command{Use: "list WALLET", Short: "List top-ups for a wallet", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		return walletMissing(doList(cmd, ctx, client.ListTopUps, &walletv1.ListTopUpsRequest{WalletName: args[0], State: topUpState, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all), args[0])
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&topUpState, "state", "", "filter by top-up state")
	cmd.AddCommand(list)

	cmd.AddCommand(&cobra.Command{Use: "get NAME", Short: "Get a top-up by name", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.GetTopUp(cmd.Context(), connect.NewRequest(&walletv1.GetTopUpRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	cmd.AddCommand(newStripeTopUpCommand(opts))

	var cbAmount int64
	var cbWallet, cbCurrency, cbIdem string
	coinbase := &cobra.Command{Use: "coinbase", Aliases: []string{"crypto", "usdc"}, Short: "Make a checkout page to add funds with crypto (paid in USDC)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.CreateCoinbaseTopUpCheckout(cmd.Context(), connect.NewRequest(&walletv1.CreateCoinbaseTopUpCheckoutRequest{
			WalletName:     cbWallet,
			AmountMinor:    cbAmount,
			Currency:       cbCurrency,
			IdempotencyKey: cbIdem,
		}))
		if err != nil {
			return walletMissing(err, cbWallet)
		}
		return ctx.write(resp.Msg)
	}}
	coinbase.Flags().StringVar(&cbWallet, "wallet", "", "wallet resource name (required)")
	coinbase.Flags().Int64Var(&cbAmount, "amount-minor", 0, "amount in minor units (cents); min 500 — required")
	coinbase.Flags().StringVar(&cbCurrency, "currency", "USD", "currency (USD; settled 1:1 in USDC)")
	coinbase.Flags().StringVar(&cbIdem, "idempotency-key", "", "client-stamped idempotency key (optional)")
	cmd.AddCommand(coinbase)

	return cmd
}

func newStripeTopUpCommand(opts *rootOptions) *cobra.Command {
	var amount int64
	var wallet, currency, card, key string
	var yes bool
	cmd := &cobra.Command{
		Use:   "stripe",
		Short: "Add funds by charging a saved card",
		Long: `Add funds to a wallet by charging a saved card. The card is charged at once.

To pay with a new card or from a bank account, open Billing in the web app. To pay with crypto, use
"metalhost wallet top-up coinbase".`,
		Example: examples(`
  metalhost wallet payment-method list
  metalhost wallet top-up stripe --wallet wallets/acme-usd --amount-minor 5000 --payment-method payment-methods/ID   # $50.00`),
		Args: cobra.NoArgs,
		RunE: withClient(opts, (*commandContext).walletClient, func(cmd *cobra.Command, _ []string, cc *commandContext, client walletv1connect.WalletServiceClient) error {
			switch {
			case card == "":
				return refuse("nothing was charged: name a saved card with --payment-method (see `metalhost wallet payment-method list`). To pay with a new card or from a bank account, open Billing in the web app%s", webAppAddress(cc))
			case wallet == "":
				return refuse("nothing was charged: name the wallet with --wallet")
			case amount <= 0:
				return refuse("nothing was charged: say how much with --amount-minor, in cents (5000 is $50.00)")
			}
			charge := output.Money(amount, currency)
			if err := askAtTerminal(cmd, yes, fmt.Sprintf("Charging %s to the saved card %s, for %s.", charge, card, wallet), "Charge "+charge+"?"); err != nil {
				return err
			}
			key = retryKey(cmd, key, "top-up")
			resp, err := client.CreateStripeTopUpIntent(cmd.Context(), connect.NewRequest(&walletv1.CreateStripeTopUpIntentRequest{
				WalletName: wallet, AmountMinor: amount, Currency: currency, PaymentMethodName: card, IdempotencyKey: key,
			}))
			if connect.CodeOf(err) == connect.CodeNotFound && wallet != walletName(wallet) {
				return &exitError{code: exitNotFound, cause: err, message: fmt.Sprintf("nothing was charged: %s. Wallets are named like %s", errorText(err), walletName(wallet))}
			}
			if err != nil {
				return unknownWithKey(err, "the card was charged", key)
			}
			return cc.write(resp.Msg)
		}),
	}
	cmd.Flags().StringVar(&wallet, "wallet", "", "wallet to add the funds to (required)")
	cmd.Flags().Int64Var(&amount, "amount-minor", 0, "amount in cents, at least 500 (required)")
	cmd.Flags().StringVar(&currency, "currency", "USD", "currency of the wallet")
	cmd.Flags().StringVar(&card, "payment-method", "", "saved card to charge (required)")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "key of an earlier attempt, to finish that one instead of charging the card again (made and printed when left out)")
	cmd.Flags().BoolVar(&yes, "yes", false, "charge the card without asking")
	return cmd
}

// webAppAddress is ", ADDRESS" of the web app, or nothing when it is not known.
func webAppAddress(cc *commandContext) string {
	if app, err := webApp(cc.profile.Endpoint); err == nil {
		return ", " + app
	}
	return ""
}

func newWalletPaymentMethodCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "payment-method", Aliases: []string{"pm"}, Short: "Manage saved payment methods (Stripe)"}

	var pages pageFlags
	var billing string
	list := &cobra.Command{Use: "list", Short: "List saved payment methods on a billing account", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		account, err := billingAccountOr(cmd, ctx, billing)
		if err != nil {
			return err
		}
		return accountMissing(doList(cmd, ctx, client.ListPaymentMethods, &walletv1.ListPaymentMethodsRequest{BillingAccountName: account, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all), account)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&billing, "billing-account", "", "billing account (default: the one of the organization in use)")
	cmd.AddCommand(list)

	var setupBilling, setupIdem string
	setup := &cobra.Command{Use: "setup-intent", Short: "Start saving a card with your own Stripe payment form", Long: `Start saving a card with your own Stripe payment form. The answer is the Stripe client secret that
the form needs. Without such a form, add the card under Billing in the web app.`, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.CreateCardSetupIntent(cmd.Context(), connect.NewRequest(&walletv1.CreateCardSetupIntentRequest{BillingAccountName: setupBilling, IdempotencyKey: setupIdem}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	setup.Flags().StringVar(&setupBilling, "billing-account", "", "billing account resource name (required)")
	setup.Flags().StringVar(&setupIdem, "idempotency-key", "", "client-stamped idempotency key (optional)")
	cmd.AddCommand(setup)

	var attachName, attachBilling, attachStripePM string
	var attachDefault bool
	attach := &cobra.Command{Use: "attach", Short: "Attach a Stripe payment method to a billing account", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.AttachPaymentMethod(cmd.Context(), connect.NewRequest(&walletv1.AttachPaymentMethodRequest{
			Name:                  attachName,
			BillingAccountName:    attachBilling,
			StripePaymentMethodId: attachStripePM,
			MakeDefault:           attachDefault,
		}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	attach.Flags().StringVar(&attachName, "name", "", "resource name for the new payment method (required)")
	attach.Flags().StringVar(&attachBilling, "billing-account", "", "billing account resource name (required)")
	attach.Flags().StringVar(&attachStripePM, "stripe-payment-method", "", "Stripe pm_ ID from confirmed SetupIntent (required)")
	attach.Flags().BoolVar(&attachDefault, "default", false, "make this the default payment method")
	cmd.AddCommand(attach)

	cmd.AddCommand(&cobra.Command{Use: "default NAME", Short: "Set a payment method as default for its billing account", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.SetDefaultPaymentMethod(cmd.Context(), connect.NewRequest(&walletv1.SetDefaultPaymentMethodRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	var yes bool
	detach := &cobra.Command{Use: "detach NAME", Short: "Remove a saved payment method", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		notice := fmt.Sprintf("Removing the payment method %s. Automatic top-up stops working if it uses this one. To use it again, it has to be entered again.", args[0])
		if err := askAtTerminal(cmd, yes, notice, "Remove it?"); err != nil {
			return err
		}
		resp, err := client.DetachPaymentMethod(cmd.Context(), connect.NewRequest(&walletv1.DetachPaymentMethodRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	detach.Flags().BoolVar(&yes, "yes", false, "remove it without asking")
	cmd.AddCommand(detach)

	return cmd
}

func newWalletAutoRechargeCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "auto-recharge", Short: "Automatic top-up: charge a saved card when the balance gets low"}

	cmd.AddCommand(&cobra.Command{Use: "get WALLET", Short: "Show the automatic top-up settings of a wallet", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.GetAutoRechargeConfig(cmd.Context(), connect.NewRequest(&walletv1.GetAutoRechargeConfigRequest{WalletName: args[0]}))
		if err != nil {
			return walletMissing(err, args[0])
		}
		return ctx.write(resp.Msg)
	}})

	cmd.AddCommand(newAutoRechargeConfigureCommand(opts))
	return cmd
}

func newAutoRechargeConfigureCommand(opts *rootOptions) *cobra.Command {
	var enabled, yes bool
	var threshold, amount int64
	var card string
	cmd := &cobra.Command{
		Use:   "configure WALLET",
		Short: "Turn automatic top-up on or off, or change its settings",
		Long: `Turn automatic top-up on or off, or change its settings.

Settings that are not named stay as they are. They can be changed only while automatic top-up is on.
--enabled=false turns it off and keeps them.`,
		Example: examples(`
  # Charge $50.00 whenever the balance is below $10.00
  metalhost wallet auto-recharge configure wallets/acme-usd --enabled --threshold-minor 1000 --amount-minor 5000 --payment-method payment-methods/ID
  # Charge $100.00 instead
  metalhost wallet auto-recharge configure wallets/acme-usd --amount-minor 10000
  metalhost wallet auto-recharge configure wallets/acme-usd --enabled=false`),
		Args: cobra.ExactArgs(1),
		RunE: withClient(opts, (*commandContext).walletClient, func(cmd *cobra.Command, args []string, cc *commandContext, client walletv1connect.WalletServiceClient) error {
			given := cmd.Flags().Changed
			settings := given("threshold-minor") || given("amount-minor") || given("payment-method")
			switch {
			case !settings && !given("enabled"):
				return refuse("nothing to change: name at least one of --enabled, --threshold-minor, --amount-minor and --payment-method")
			case settings && given("enabled") && !enabled:
				return refuse("nothing was changed: --enabled=false turns automatic top-up off and keeps its settings. Leave out the other flags")
			case given("enabled") && !enabled:
				return walletMissing(do(cmd, cc, client.ConfigureAutoRecharge, &walletv1.ConfigureAutoRechargeRequest{WalletName: args[0]}), args[0])
			}
			resp, err := client.GetAutoRechargeConfig(cmd.Context(), connect.NewRequest(&walletv1.GetAutoRechargeConfigRequest{WalletName: args[0]}))
			if err != nil {
				return walletMissing(err, args[0])
			}
			now := resp.Msg.GetConfig()
			if !now.GetEnabled() && !enabled {
				return refuse("nothing was changed: automatic top-up is off, and its settings can be changed only while it is on. Add --enabled to turn it on")
			}
			// The request replaces all settings, so it repeats those that stay.
			req := &walletv1.ConfigureAutoRechargeRequest{
				WalletName: args[0], Enabled: true,
				ThresholdMinor: now.GetThresholdMinor(), AmountMinor: now.GetAmountMinor(), PaymentMethodName: now.GetPaymentMethodName(),
			}
			if given("threshold-minor") {
				req.ThresholdMinor = threshold
			}
			if given("amount-minor") {
				req.AmountMinor = amount
			}
			if given("payment-method") {
				req.PaymentMethodName = card
			}
			var missing []string
			if req.GetThresholdMinor() <= 0 {
				missing = append(missing, "--threshold-minor (above 0)")
			}
			if req.GetAmountMinor() <= 0 {
				missing = append(missing, "--amount-minor (above 0)")
			}
			if req.GetPaymentMethodName() == "" {
				missing = append(missing, "--payment-method")
			}
			if len(missing) > 0 {
				return refuse("nothing was changed: automatic top-up also needs %s", strings.Join(missing, ", "))
			}
			notice := fmt.Sprintf("Whenever the balance of %s is below %s, %s will be charged to %s.",
				args[0], output.Money(req.GetThresholdMinor(), now.GetCurrency()), output.Money(req.GetAmountMinor(), now.GetCurrency()), req.GetPaymentMethodName())
			if err := askAtTerminal(cmd, yes, notice, "Save this?"); err != nil {
				return err
			}
			return do(cmd, cc, client.ConfigureAutoRecharge, req)
		}),
	}
	cmd.Flags().BoolVar(&enabled, "enabled", false, "turn automatic top-up on, or off with --enabled=false (left out: it stays as it is)")
	cmd.Flags().Int64Var(&threshold, "threshold-minor", 0, "top up when the balance is below this, in cents")
	cmd.Flags().Int64Var(&amount, "amount-minor", 0, "how much to charge each time, in cents, at least 500")
	cmd.Flags().StringVar(&card, "payment-method", "", "saved card to charge")
	cmd.Flags().BoolVar(&yes, "yes", false, "save without asking")
	return cmd
}

func newWalletAlertsCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "alerts", Short: "Configure low-balance / days-remaining alerts"}

	cmd.AddCommand(&cobra.Command{Use: "get WALLET", Short: "Get current alert thresholds", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.GetWalletAlerts(cmd.Context(), connect.NewRequest(&walletv1.GetWalletAlertsRequest{WalletName: args[0]}))
		if err != nil {
			return walletMissing(err, args[0])
		}
		return ctx.write(resp.Msg)
	}})

	var balanceAlert int64
	var daysAlert int32
	var clearBalance, clearDays bool
	configure := &cobra.Command{Use: "configure WALLET", Short: "Set or clear alert thresholds (an alert that is not named stays as it is)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		req := &walletv1.ConfigureWalletAlertsRequest{WalletName: args[0]}
		// In a request 0 clears an alert, and a missing one stays as it is.
		setBalance, setDays := cmd.Flags().Changed("balance-alert-minor"), cmd.Flags().Changed("days-remaining-alert")
		switch {
		case setBalance && clearBalance, setDays && clearDays:
			return refuse("nothing was changed: an alert cannot be set and cleared at once")
		case !setBalance && !clearBalance && !setDays && !clearDays:
			return refuse("nothing to change: name at least one of --balance-alert-minor, --days-remaining-alert, --clear-balance-alert and --clear-days-alert")
		}
		if setBalance || clearBalance {
			req.BalanceAlertMinor = &balanceAlert
		}
		if setDays || clearDays {
			req.DaysRemainingAlert = &daysAlert
		}
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		resp, err := client.ConfigureWalletAlerts(cmd.Context(), connect.NewRequest(req))
		if err != nil {
			return walletMissing(err, args[0])
		}
		return ctx.write(resp.Msg)
	}}
	configure.Flags().Int64Var(&balanceAlert, "balance-alert-minor", 0, "alert when the balance falls below this, in cents")
	configure.Flags().Int32Var(&daysAlert, "days-remaining-alert", 0, "alert when the balance lasts for fewer days than this")
	configure.Flags().BoolVar(&clearBalance, "clear-balance-alert", false, "turn the balance alert off")
	configure.Flags().BoolVar(&clearDays, "clear-days-alert", false, "turn the days-remaining alert off")
	cmd.AddCommand(configure)

	return cmd
}

func newWalletInvoiceCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "invoice", Aliases: []string{"invoices"}, Short: "Invoices (monthly statements per billing account)"}

	var pages pageFlags
	var billing string
	list := &cobra.Command{Use: "list", Short: "List invoices for a billing account", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		account, err := billingAccountOr(cmd, ctx, billing)
		if err != nil {
			return err
		}
		return accountMissing(doList(cmd, ctx, client.ListInvoices, &walletv1.ListInvoicesRequest{BillingAccountName: account, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all), account)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&billing, "billing-account", "", "billing account (default: the one of the organization in use)")
	cmd.AddCommand(list)

	cmd.AddCommand(&cobra.Command{Use: "get NAME", Short: "Get an invoice", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		name, err := statementName(cmd, ctx, args[0])
		if err != nil {
			return err
		}
		resp, err := client.GetInvoice(cmd.Context(), connect.NewRequest(&walletv1.GetInvoiceRequest{Name: name}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	cmd.AddCommand(&cobra.Command{Use: "pdf NAME", Short: "Get a presigned URL to download the invoice PDF (1h TTL)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		name, err := statementName(cmd, ctx, args[0])
		if err != nil {
			return err
		}
		resp, err := client.DownloadInvoicePDF(cmd.Context(), connect.NewRequest(&walletv1.DownloadInvoicePDFRequest{Name: name}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	return cmd
}

// usageScope is whose usage to show: what was named, else the active project, else the active
// organization.
func usageScope(cc *commandContext, project, org string) (string, string, error) {
	if project == "" && org == "" {
		if project = cc.profile.Project; project == "" {
			org = cc.profile.Organization
		}
	}
	if project == "" && org == "" {
		return "", "", refuse("name a project with --project, or an organization with --org")
	}
	return project, org, nil
}

func newWalletUsageCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "usage", Short: "Query + export usage data"}

	var queryProject, queryOrg, queryMeter, queryBucket string
	var queryGroupBy []string
	var querySince time.Duration
	var pages pageFlags
	query := &cobra.Command{Use: "query", Short: "Query usage (bucketed, optionally grouped)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		project, org, err := usageScope(ctx, queryProject, queryOrg)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		end := time.Now().Unix()
		start := time.Now().Add(-querySince).Unix()
		return doList(cmd, ctx, client.QueryUsage, &walletv1.QueryUsageRequest{
			ProjectName:      project,
			OrganizationName: org,
			MeterPrefix:      queryMeter,
			StartTimeUnix:    start,
			EndTimeUnix:      end,
			Bucket:           queryBucket,
			GroupBy:          queryGroupBy,
			PageSize:         effectivePageSize(pages),
			PageToken:        pages.pageToken,
		}, pages.all)
	}}
	addPageFlags(query, &pages)
	query.Flags().StringVar(&queryProject, "project", "", "usage of this project (default: the active project)")
	query.Flags().StringVar(&queryOrg, "org", "", "usage of a whole organization (the default when no project is active)")
	query.Flags().StringVar(&queryMeter, "meter-prefix", "", "filter by meter prefix (optional)")
	query.Flags().StringVar(&queryBucket, "bucket", "day", "day | month")
	query.Flags().StringSliceVar(&queryGroupBy, "group-by", nil, "group by: project, meter, resource, datacenter (repeatable)")
	query.Flags().DurationVar(&querySince, "since", 7*24*time.Hour, "lookback duration")
	cmd.AddCommand(query)

	var expProject, expOrg, expMeter, expFormat string
	var expSince time.Duration
	var expRows int32
	export := &cobra.Command{Use: "export", Short: "Export usage to a presigned CSV/NDJSON URL", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		project, org, err := usageScope(ctx, expProject, expOrg)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		end := time.Now().Unix()
		start := time.Now().Add(-expSince).Unix()
		resp, err := client.ExportUsage(cmd.Context(), connect.NewRequest(&walletv1.ExportUsageRequest{
			ProjectName:      project,
			OrganizationName: org,
			MeterPrefix:      expMeter,
			StartTimeUnix:    start,
			EndTimeUnix:      end,
			Format:           expFormat,
			MaxRows:          expRows,
		}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	export.Flags().StringVar(&expProject, "project", "", "usage of this project (default: the active project)")
	export.Flags().StringVar(&expOrg, "org", "", "usage of a whole organization (the default when no project is active)")
	export.Flags().StringVar(&expMeter, "meter-prefix", "", "filter by meter prefix")
	export.Flags().StringVar(&expFormat, "file-format", "csv", "exported file format: csv | ndjson")
	export.Flags().Int32Var(&expRows, "max-rows", 0, "max rows (0 = server default)")
	export.Flags().DurationVar(&expSince, "since", 30*24*time.Hour, "lookback duration")
	cmd.AddCommand(export)

	return cmd
}

func newWalletForecastCommand(opts *rootOptions) *cobra.Command {
	var billing, period string
	cmd := &cobra.Command{Use: "forecast", Short: "Month-to-date spend + cost forecast for a billing account", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.walletClient()
		if err != nil {
			return err
		}
		account, err := billingAccountOr(cmd, ctx, billing)
		if err != nil {
			return err
		}
		resp, err := client.GetCostForecast(cmd.Context(), connect.NewRequest(&walletv1.GetCostForecastRequest{BillingAccountName: account, Period: period}))
		if err != nil {
			return accountMissing(err, account)
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().StringVar(&billing, "billing-account", "", "billing account (default: the one of the organization in use)")
	cmd.Flags().StringVar(&period, "period", "", "monthly (default) | weekly | daily")
	return cmd
}
