// Package profiles is the `profile` command, which the customer CLI and the bare CLI runtime share.
// It needs none of the API's messages.
package profiles

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/config"
	"github.com/AES-Services/metalhost-cli/internal/httpclient"
	"github.com/AES-Services/metalhost-cli/internal/output"
)

// commands is what every subcommand needs: where the configuration file is, once the flags are
// read, and the error for a command that cannot be done as it was typed.
type commands struct {
	path   func() string
	refuse func(format string, args ...any) error
}

// NewCommand builds the `profile` command.
func NewCommand(path func() string, refuse func(format string, args ...any) error) *cobra.Command {
	c := commands{path: path, refuse: refuse}
	cmd := &cobra.Command{Use: "profile", Short: "Manage CLI profiles"}
	cmd.AddCommand(c.list(), c.create(), c.use(), c.set(), c.delete())
	return cmd
}

func (c commands) list() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List profiles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(c.path())
			if err != nil {
				return err
			}
			for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
				marker := " "
				if name == cfg.CurrentProfile {
					marker = "*"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", marker, name)
			}
			return nil
		},
	}
}

func (c commands) create() *cobra.Command {
	var prof config.Profile
	cmd := &cobra.Command{
		Use:   "create NAME",
		Short: "Create a profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if prof.Endpoint == "" {
				return c.refuse("--endpoint is required")
			}
			if err := httpclient.CheckEndpoint(prof.Endpoint); err != nil {
				return c.refuse("%v", err)
			}
			cfg, err := config.Load(c.path())
			if err != nil {
				return err
			}
			name := args[0]
			if old := cfg.Profiles[name]; old != nil {
				// A script that makes its profile on every run goes on, and keeps the key.
				if old.Endpoint == prof.Endpoint && old.Organization == prof.Organization && old.Project == prof.Project && old.Region == prof.Region {
					fmt.Fprintf(cmd.OutOrStdout(), "profile %q already exists with these settings\n", name)
					return nil
				}
				return c.refuse("the profile %q already exists. Change it with `metalhost profile set %s`, or delete it first", name, name)
			}
			cfg.Profiles[name] = &prof
			if cfg.CurrentProfile == "" {
				cfg.CurrentProfile = name
			}
			if err := config.Save(c.path(), cfg); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created profile %q\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&prof.Endpoint, "endpoint", "", "Metalhost API endpoint")
	cmd.Flags().StringVar(&prof.Project, "project", "", "default project")
	cmd.Flags().StringVar(&prof.Organization, "organization", "", "default organization")
	cmd.Flags().StringVar(&prof.Region, "region", "", "default region/datacenter")
	return cmd
}

func (c commands) use() *cobra.Command {
	return &cobra.Command{
		Use:   "use NAME",
		Short: "Select active profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(c.path())
			if err != nil {
				return err
			}
			if cfg.Profiles[args[0]] == nil {
				return fmt.Errorf("%w: %s", config.ErrProfileNotFound, args[0])
			}
			cfg.CurrentProfile = args[0]
			if err := config.Save(c.path(), cfg); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "using profile %q\n", args[0])
			return nil
		},
	}
}

func (c commands) set() *cobra.Command {
	var given config.Profile
	cmd := &cobra.Command{
		Use:   "set NAME",
		Short: "Change the defaults of a profile",
		Long:  "Change the defaults of a profile. What you do not name stays as it is; an empty value, as in --project \"\", clears it.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(c.path())
			if err != nil {
				return err
			}
			prof := cfg.Profiles[args[0]]
			if prof == nil {
				return fmt.Errorf("%w: %s", config.ErrProfileNotFound, args[0])
			}
			if cmd.Flags().Changed("endpoint") {
				if err := httpclient.CheckEndpoint(given.Endpoint); err != nil {
					return c.refuse("%v", err)
				}
			}
			if err := output.CheckFormat(given.Format); err != nil {
				return c.refuse("%v", err)
			}
			fields := map[string][2]*string{
				"endpoint":     {&prof.Endpoint, &given.Endpoint},
				"project":      {&prof.Project, &given.Project},
				"organization": {&prof.Organization, &given.Organization},
				"region":       {&prof.Region, &given.Region},
				"format":       {&prof.Format, &given.Format},
			}
			changed := false
			for flag, f := range fields {
				if cmd.Flags().Changed(flag) {
					*f[0], changed = *f[1], true
				}
			}
			if !changed {
				return c.refuse("name what to change: --%s", strings.Join(slices.Sorted(maps.Keys(fields)), ", --"))
			}
			if err := config.Save(c.path(), cfg); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "updated profile %q\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&given.Endpoint, "endpoint", "", "Metalhost API endpoint")
	cmd.Flags().StringVar(&given.Project, "project", "", "default project")
	cmd.Flags().StringVar(&given.Organization, "organization", "", "default organization")
	cmd.Flags().StringVar(&given.Region, "region", "", "default region/datacenter")
	cmd.Flags().StringVar(&given.Format, "format", "", "default output format")
	return cmd
}

func (c commands) delete() *cobra.Command {
	return &cobra.Command{
		Use:   "delete NAME",
		Short: "Delete a profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(c.path())
			if err != nil {
				return err
			}
			if cfg.Profiles[args[0]] == nil {
				return fmt.Errorf("%w: %s", config.ErrProfileNotFound, args[0])
			}
			delete(cfg.Profiles, args[0])
			if cfg.CurrentProfile == args[0] {
				cfg.CurrentProfile = ""
			}
			if err := config.Save(c.path(), cfg); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted profile %q\n", args[0])
			return nil
		},
	}
}
