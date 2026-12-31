package command

import (
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	auditv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/audit/v1"
	quotav1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/quota/v1"
)

func newQuotaCommand(opts *rootOptions) *cobra.Command {
	var project string
	list := func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, project)
		if err != nil {
			return err
		}
		client, err := ctx.quotaClient()
		if err != nil {
			return err
		}
		resp, err := client.GetMyQuotas(cmd.Context(), connect.NewRequest(&quotav1.GetMyQuotasRequest{ProjectName: projectName}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}
	cmd := &cobra.Command{Use: "quota", Short: "See quotas and how much of them is used, and ask for more", RunE: list}
	cmd.Flags().StringVar(&project, "project", "", "project")
	cmd.AddCommand(&cobra.Command{Use: "list", Short: "List the quotas of a project and how much of them is used", Args: cobra.NoArgs, RunE: list})
	return cmd
}

func newAuditCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "audit", Short: "Search audit events"}
	var pages pageFlags
	var project, action, principal string
	var since time.Duration
	search := &cobra.Command{Use: "search", Aliases: []string{"list"}, Short: "Search audit events", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, project)
		if err != nil {
			return err
		}
		client, err := ctx.auditClient()
		if err != nil {
			return err
		}
		var min int64
		if since > 0 {
			min = time.Now().Add(-since).Unix()
		}
		return doList(cmd, ctx, client.SearchEvents, &auditv1.SearchEventsRequest{ProjectName: projectName, ActionPrefix: action, PrincipalPrefix: principal, MinTimestampUnix: min, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(search, &pages)
	search.Flags().StringVar(&project, "project", "", "project")
	search.Flags().StringVar(&action, "action-prefix", "", "action prefix")
	search.Flags().StringVar(&principal, "principal-prefix", "", "principal prefix")
	search.Flags().DurationVar(&since, "since", 24*time.Hour, "lookback duration")
	cmd.AddCommand(search)
	return cmd
}
