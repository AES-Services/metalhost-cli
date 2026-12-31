package command

import (
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/output"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/ops/v1"
)

func newOpsCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "ops", Aliases: []string{"operations"}, Short: "Inspect long-running operations"}
	var pages pageFlags
	var project string
	list := &cobra.Command{
		Use:   "list",
		Short: "List operations",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.opsClient()
			if err != nil {
				return err
			}
			return doList(cmd, ctx, client.ListOperations, &opsv1.ListOperationsRequest{ProjectName: projectName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
		},
	}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&project, "project", "", "project scope")
	cmd.AddCommand(list)
	cmd.AddCommand(&cobra.Command{
		Use:   "get NAME",
		Short: "Get operation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.opsClient()
			if err != nil {
				return err
			}
			resp, err := client.GetOperation(cmd.Context(), connect.NewRequest(&opsv1.GetOperationRequest{Name: args[0]}))
			if err != nil {
				return err
			}
			return ctx.write(resp.Msg)
		},
	})
	var timeout time.Duration
	wait := &cobra.Command{
		Use:   "wait NAME",
		Short: "Wait until an operation ends; fails when the operation did",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			last, err := ctx.waitFor(args[0], timeout)
			if last != nil {
				if writeErr := output.Write(cmd.OutOrStdout(), ctx.profile.Format, last); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	wait.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long to wait (0 = no limit)")
	cmd.AddCommand(wait)
	return cmd
}
