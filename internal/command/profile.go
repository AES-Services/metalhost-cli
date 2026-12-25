package command

import (
	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/profiles"
)

func newProfileCommand(opts *rootOptions) *cobra.Command {
	return profiles.NewCommand(func() string { return opts.configPath }, refuse)
}
