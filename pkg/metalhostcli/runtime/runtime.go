// Package runtime is the proto-free half of the Metalhost CLI library.
//
// It exposes:
//   - Options / Profile aliases consumers need
//   - NewRootCommand — builds a BARE cobra root (persistent flags + version +
//     profile management). No customer commands are attached here, and no
//     SDK gen/metalhost/* packages are imported transitively.
//   - Runtime helpers (RuntimeFromCommand, SDKConfig, Write) for callers that
//     want to make API calls themselves once authenticated.
//
// The customer-facing CLI (`metalhost` binary) wraps this package in
// pkg/metalhostcli, which adds the full vm/disk/network/... command tree.
//
// Internal admin tools (the `mh` binary in the Metalhost backend repo) import
// this package directly to avoid pulling in customer proto descriptors and
// triggering a duplicate-registration panic — the backend already has its own
// generated copy of those proto packages.
package runtime

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/config"
	"github.com/AES-Services/metalhost-cli/internal/httpclient"
	"github.com/AES-Services/metalhost-cli/internal/output"
	"github.com/AES-Services/metalhost-cli/internal/profiles"
	"github.com/AES-Services/metalhost-cli/internal/version"
	"github.com/AES-Services/metalhost-sdk/metalhost"
)

// Options configures the bare cobra root produced by NewRootCommand.
type Options struct {
	// Use is the cobra Use string (binary name).
	Use string
	// Short is the one-line description shown in --help.
	Short string
	// UserAgent is sent on outgoing API calls. Falls back to a derived value.
	UserAgent string
}

// Profile is re-exported for callers that want to type Profile pointers
// without depending on internal/config directly.
type Profile = config.Profile

// Runtime carries the active profile + the user-agent string for outgoing
// requests. Build one with RuntimeFromCommand at the start of a RunE handler.
type Runtime struct {
	Profile   *Profile
	UserAgent string
}

type rootOptions struct {
	configPath string
	profile    string
	endpoint   string
	format     string
	quiet      bool
	use        string
	userAgent  string
}

// NewRootCommand returns a bare cobra root command — persistent flags, plus
// the truly common subcommands (`version`, `profile`). Callers attach their
// own command tree on top.
func NewRootCommand(opts Options) *cobra.Command {
	ro := &rootOptions{
		use:       firstNonEmpty(opts.Use, "metalhost"),
		userAgent: firstNonEmpty(opts.UserAgent, "metalhost-cli"),
	}
	short := firstNonEmpty(opts.Short, "Metalhost CLI")
	cmd := &cobra.Command{
		Use:          ro.use,
		Short:        short,
		SilenceUsage: true,
	}
	cmd.PersistentFlags().StringVar(&ro.configPath, "config", "", "config file path")
	cmd.PersistentFlags().StringVar(&ro.profile, "profile", "", "profile name")
	cmd.PersistentFlags().StringVar(&ro.endpoint, "endpoint", "", "Metalhost API endpoint")
	cmd.PersistentFlags().StringVarP(&ro.format, "format", "o", "", "output format: table, json, yaml")
	cmd.PersistentFlags().BoolVarP(&ro.quiet, "quiet", "q", false, "print only resource names (for scripting)")

	cmd.AddCommand(newVersionCommand(ro))
	cmd.AddCommand(profiles.NewCommand(func() string { return ro.configPath }, fmt.Errorf))
	return cmd
}

// RuntimeFromCommand reads the persistent flags off the root command and
// builds a Runtime tied to the active profile. RunE handlers should call this
// first; surface its error to the user.
func RuntimeFromCommand(cmd *cobra.Command, userAgent string) (*Runtime, error) {
	configPath, _ := cmd.Root().PersistentFlags().GetString("config")
	profileName, _ := cmd.Root().PersistentFlags().GetString("profile")
	endpoint, _ := cmd.Root().PersistentFlags().GetString("endpoint")
	format, _ := cmd.Root().PersistentFlags().GetString("format")
	quiet, _ := cmd.Root().PersistentFlags().GetBool("quiet")

	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	prof, _, err := cfg.Active(profileName)
	if err != nil {
		return nil, err
	}
	if endpoint != "" {
		prof.Endpoint = endpoint
	}
	if format != "" {
		prof.Format = format
	}
	if quiet {
		prof.Format = "name"
	}
	if strings.TrimSpace(userAgent) == "" {
		userAgent = "metalhost-cli/" + version.Version + " (" + version.Commit + ")"
	}
	return &Runtime{Profile: prof, UserAgent: userAgent}, nil
}

// SDKConfig converts the active Runtime into a metalhost SDK Config. Returns
// a clear error when no endpoint is set (the most common misconfiguration), or
// when the API key must not be sent to it.
func (r *Runtime) SDKConfig() (metalhost.Config, error) {
	if r == nil || r.Profile == nil || strings.TrimSpace(r.Profile.Endpoint) == "" {
		return metalhost.Config{}, errors.New("endpoint is required; set METALHOST_ENDPOINT or run `metalhost profile create NAME --endpoint URL`")
	}
	if err := httpclient.CheckEndpoint(r.Profile.Endpoint); err != nil {
		return metalhost.Config{}, err
	}
	return metalhost.Config{
		Endpoint:   r.Profile.Endpoint,
		APIKey:     r.Profile.APIKey,
		HTTPClient: httpclient.New(r.Profile.APIKey, r.UserAgent),
		UserAgent:  r.UserAgent,
	}, nil
}

// Write renders a value to stdout in the active profile's format.
func (r *Runtime) Write(value any) error {
	return output.Write(os.Stdout, r.Profile.Format, value)
}

// ── helpers ───────────────────────────────────────────────────────────────

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func newVersionCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print CLI version",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return output.Write(cmd.OutOrStdout(), "table",
				fmt.Sprintf("%s %s (%s, %s)", opts.use, version.Version, version.Commit, version.Date))
		},
	}
}
