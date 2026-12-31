package command

import (
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
)

// installISOWait is how long --wait waits by itself for a VM that installs from an ISO. The server may
// have to copy the ISO to the datacenter first, for most of an hour. With the usual limit, a create
// that goes well would be reported as timed out, and a script might create the VM again.
const installISOWait = time.Hour

// prepareISOInstall is for a VM that installs from an ISO, and does nothing for any other. It gives
// --wait the time that such a create needs, and says which settings the new system may not take over.
func prepareISOInstall(cmd *cobra.Command, cc *commandContext, spec *computev1.VirtualMachineSpec) {
	if strings.TrimSpace(spec.GetBoot().GetInstallIso()) == "" {
		return
	}
	if !cmd.Flags().Changed("wait-timeout") {
		cc.root.waitTimeout = installISOWait
	}
	if len(spec.GetUsers()) > 0 || strings.TrimSpace(spec.GetCloudInit()) != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), "The login user, SSH keys, password and user data are used only if the system you install runs cloud-init. Otherwise the installer creates the users.")
	}
}

func vmEjectISOCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{Use: "eject-iso NAME", Short: "Eject the ISO that a VM was installed from", Long: `Take the ISO out of the CD-ROM drive of a VM that was created with --install-iso, for good. It cannot
be inserted into that VM again.

The VM can be running or stopped. If it is running, unmount the ISO in it first: while the system
still uses the ISO, the eject fails. Then unmount it or stop the VM, and eject again.

Until the ISO is ejected, the VM cannot be cloned or backed up as a whole.`, Example: examples(`
  metalhost vm eject-iso web-1 --wait`), Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		if err := confirm(cmd, yes, fmt.Sprintf("Eject the ISO of %s? If the VM is running, unmount the ISO in it first. It cannot be inserted into this VM again.", args[0])); err != nil {
			return err
		}
		resp, err := client.EjectInstallMedia(cmd.Context(), connect.NewRequest(&computev1.EjectInstallMediaRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}
