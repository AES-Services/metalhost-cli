package command

import (
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	webhooksv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/webhooks/v1"
)

const webhookEventHelp = "event type to send, such as compute.vm.create; \"compute.vm.*\" is every VM event, \"*\" is everything (repeatable)"

func newWebhooksCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "webhook", Aliases: []string{"webhooks"}, Short: "Manage webhook subscriptions"}
	cmd.AddCommand(observabilityRPC(opts, "create-from-file", "metalhost.webhooks.v1.WebhooksService", "CreateSubscription", true, true))
	cmd.AddCommand(observabilityRPC(opts, "rotate", "metalhost.webhooks.v1.WebhooksService", "RotateSubscriptionSecret", true, true))
	var pages pageFlags
	var project string
	list := &cobra.Command{Use: "list", Short: "List webhook subscriptions", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, project)
		if err != nil {
			return err
		}
		client, err := ctx.webhooksClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListSubscriptions, &webhooksv1.ListSubscriptionsRequest{ProjectName: projectName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&project, "project", "", "project")
	cmd.AddCommand(list)
	cmd.AddCommand(&cobra.Command{Use: "get NAME", Short: "Get webhook subscription", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.webhooksClient()
		if err != nil {
			return err
		}
		return do(cmd, ctx, client.GetSubscription, &webhooksv1.GetSubscriptionRequest{Name: args[0]})
	}})

	cmd.AddCommand(newWebhookCreateCommand(opts))
	cmd.AddCommand(newWebhookUpdateCommand(opts))
	cmd.AddCommand(newWebhookDeleteCommand(opts))

	var delPages pageFlags
	deliveries := &cobra.Command{Use: "deliveries NAME", Short: "List delivery attempts for a subscription", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.webhooksClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListDeliveries, &webhooksv1.ListDeliveriesRequest{
			SubscriptionName: args[0],
			PageSize:         effectivePageSize(delPages),
			PageToken:        delPages.pageToken,
		}, delPages.all)
	}}
	addPageFlags(deliveries, &delPages)
	cmd.AddCommand(deliveries)

	return cmd
}

// webhookURL is where a webhook sends its events. The flag was called --endpoint, which is also the
// name of the global flag for the API address. The command's own flag wins over the global one, so
// --endpoint means the API only when --url is there as well.
type webhookURL struct{ url, endpoint string }

func (f *webhookURL) addFlags(cmd *cobra.Command, usage string) {
	cmd.Flags().StringVar(&f.url, "url", "", usage)
	cmd.Flags().StringVar(&f.endpoint, "endpoint", "", "")
	_ = cmd.Flags().MarkHidden("endpoint")
}

// apiEndpoint makes an --endpoint that is given together with --url choose the API. It has to run
// before anything is asked there.
func apiEndpoint(cmd *cobra.Command, opts *rootOptions) {
	if endpoint := cmd.Flags().Lookup("endpoint"); endpoint != nil && endpoint.Changed && cmd.Flags().Changed("url") {
		opts.endpoint = endpoint.Value.String()
	}
}

// resolve returns the URL that was given, if one was. It has to run before the API is chosen.
func (f *webhookURL) resolve(cmd *cobra.Command, opts *rootOptions) (string, bool) {
	apiEndpoint(cmd, opts)
	switch {
	case cmd.Flags().Changed("url"):
		return f.url, true
	case cmd.Flags().Changed("endpoint"):
		fmt.Fprintf(cmd.ErrOrStderr(), "The webhook will call %s. --endpoint is the old name of --url here; use --url.\n", f.endpoint)
		return f.endpoint, true
	}
	return "", false
}

// webhookName completes the name that a person chose for a new webhook.
func webhookName(name string) string {
	if name == "" || strings.Contains(name, "/") {
		return name
	}
	return "webhook-subscriptions/" + name
}

func newWebhookCreateCommand(opts *rootOptions) *cobra.Command {
	var name, project string
	var events []string
	var target webhookURL
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a webhook subscription (its secret is shown only once)",
		Example: examples(`
  metalhost webhook create --url https://hooks.example.com/metalhost --event "compute.vm.*"`),
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, given := target.resolve(cmd, opts)
			if !given {
				return refuse("--url is required: the https address that gets the events")
			}
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.webhooksClient()
			if err != nil {
				return err
			}
			name = webhookName(name)
			resp, err := client.CreateSubscription(cmd.Context(), connect.NewRequest(&webhooksv1.CreateSubscriptionRequest{
				Name:        name,
				ProjectName: projectName,
				EndpointUrl: url,
				EventTypes:  events,
			}))
			if err != nil {
				return err
			}
			if len(events) == 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "This webhook gets nothing yet: no --event was given. Add event types with `metalhost webhook update %s --event TYPE`.\n", resp.Msg.GetSubscription().GetName())
			}
			return writeSecret(ctx, resp.Msg, resp.Msg.GetSecret())
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "name of the subscription, such as acme-builds. No other webhook at Metalhost can have the same one, and the name of a deleted webhook stays taken (one is made when you give none)")
	cmd.Flags().StringVar(&project, "project", "", "project (defaults to active project)")
	target.addFlags(cmd, "https address that gets the events (required)")
	cmd.Flags().StringSliceVar(&events, "event", nil, webhookEventHelp)
	return cmd
}

func newWebhookUpdateCommand(opts *rootOptions) *cobra.Command {
	var state string
	var events []string
	var replaceEvents bool
	var target webhookURL
	cmd := &cobra.Command{
		Use:   "update NAME",
		Short: "Change a webhook subscription's address, event types or state",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := &webhooksv1.UpdateSubscriptionRequest{Name: args[0], EventTypes: events}
			if url, given := target.resolve(cmd, opts); given {
				req.EndpointUrl = &url
			}
			if cmd.Flags().Changed("state") {
				req.State = &state
			}
			req.ReplaceEventTypes = replaceEvents || cmd.Flags().Changed("event")
			if req.EndpointUrl == nil && req.State == nil && !req.ReplaceEventTypes {
				return refuse("nothing to change: give --url, --event or --state")
			}
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.webhooksClient()
			if err != nil {
				return err
			}
			return do(cmd, ctx, client.UpdateSubscription, req)
		},
	}
	target.addFlags(cmd, "new https address that gets the events")
	cmd.Flags().StringSliceVar(&events, "event", nil, webhookEventHelp+"; replaces all the current ones")
	cmd.Flags().BoolVar(&replaceEvents, "replace-events", false, "without --event: remove every event type, so that nothing is sent")
	cmd.Flags().StringVar(&state, "state", "", "ACTIVE, or PAUSED to send nothing for now")
	return cmd
}

func newWebhookDeleteCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{Use: "delete NAME", Short: "Delete a webhook subscription", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.webhooksClient()
		if err != nil {
			return err
		}
		// Deleting a webhook that does not exist is answered like one that was deleted.
		found, err := client.GetSubscription(cmd.Context(), connect.NewRequest(&webhooksv1.GetSubscriptionRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		sub := found.Msg.GetSubscription()
		notice := fmt.Sprintf("Deleting webhook %s: %s gets no more events, and its secret is gone for good.", sub.GetName(), sub.GetEndpointUrl())
		if err := askAtTerminal(cmd, yes, notice, "Delete it?"); err != nil {
			return err
		}
		resp, err := client.DeleteSubscription(cmd.Context(), connect.NewRequest(&webhooksv1.DeleteSubscriptionRequest{Name: sub.GetName()}))
		if err != nil {
			return err
		}
		return writeDeleted(cmd, ctx, "webhook", sub.GetName(), resp.Msg)
	}}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the question")
	return cmd
}
