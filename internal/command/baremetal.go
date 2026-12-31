package command

import (
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/output"
	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1/baremetalv1connect"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
)

// newBareMetalCommand exposes the full bare-metal lifecycle: order a server from the catalog and
// follow the order, its handover, contract and invoices (baremetal_sales.go, baremetal_contract.go),
// run BMC operations (power / reinstall / console / rescue / boot device), and manage the org's
// bring-your-own-OS ISO library. Mirrors the per-service VM command tree.
func newBareMetalCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "baremetal",
		Aliases: []string{"bare-metal", "bm"},
		Short:   "Order, operate and end bare-metal servers",
		Example: examples(`
  metalhost baremetal catalog list
  metalhost baremetal preview --sku SKU --term 12
  metalhost baremetal order web-1 --sku SKU --term 12 --os-image ubuntu-24-04 \
      --ssh-key-name SSH_KEY --accept-terms VERSION
  metalhost baremetal orders list --open
  metalhost baremetal power web-1 --action reboot
  metalhost baremetal contract end web-1`),
	}
	cmd.AddCommand(
		bmCatalogCommand(opts),
		bmPreviewCommand(opts),
		bmOrderCommand(opts),
		bmOrdersCommand(opts),
		bmQuotesCommand(opts),
		bmSavedPricesCommand(opts),
		bmHandoverCommand(opts),
		bmContractCommand(opts),
		bmAutorenewOffCommand(opts),
		bmInvoicesCommand(opts),
		bmReplacedCommand("offers", "available"),
		bmReplacedCommand("quote"),
		bmInventoryCommand(opts),
		bmListCommand(opts),
		bmGetCommand(opts),
		bmReleaseCommand(opts),
		bmRenewCommand(opts),
		bmPowerCommand(opts),
		bmReinstallCommand(opts),
		bmConsoleCommand(opts),
		bmRescueCommand(opts),
		bmBootDeviceCommand(opts),
		bmISOCommand(opts),
	)
	return cmd
}

// bmReplacedCommand answers a command whose API call the server no longer takes. It accepts whatever
// flags the command had, so an old command line gets the explanation instead of "unknown flag".
func bmReplacedCommand(name string, aliases ...string) *cobra.Command {
	return &cobra.Command{
		Use: name, Aliases: aliases, Hidden: true,
		Short:              "No longer available: " + orderedFromCatalog,
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE:               func(*cobra.Command, []string) error { return refuse("%s", orderedFromCatalog) },
	}
}

func bmInventoryCommand(opts *rootOptions) *cobra.Command {
	var pages pageFlags
	var dc string
	cmd := &cobra.Command{
		Use:   "inventory",
		Short: "List the full published bare-metal fleet (available + leased)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			return doList(cmd, ctx, client.ListBareMetalInventory, &baremetalv1.ListBareMetalInventoryRequest{
				DatacenterName: qualifyName(dc, "datacenters/"),
				PageSize:       effectivePageSize(pages),
				PageToken:      pages.pageToken,
			}, pages.all)
		},
	}
	addPageFlags(cmd, &pages)
	cmd.Flags().StringVar(&dc, "datacenter", "", "filter to one datacenter, e.g. us-dal-1")
	return cmd
}

// --- Instances ----------------------------------------------------------------------------

func bmListCommand(opts *rootOptions) *cobra.Command {
	var pages pageFlags
	var project string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List your bare-metal instances",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			return doList(cmd, ctx, client.ListBareMetalInstances, &baremetalv1.ListBareMetalInstancesRequest{
				ProjectName: projectName,
				PageSize:    effectivePageSize(pages),
				PageToken:   pages.pageToken,
			}, pages.all)
		},
	}
	addPageFlags(cmd, &pages)
	cmd.Flags().StringVar(&project, "project", "", "project (defaults to active profile project)")
	return cmd
}

func bmGetCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get NAME",
		Short: "Get a bare-metal instance",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.GetBareMetalInstance(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalInstanceRequest{
				Name: qualifyName(args[0], "bare-metal-instances/"),
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
}

func bmReleaseCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "release NAME",
		Short: "Release a server without a contract (refused while a monthly term is active)",
		Long: `Release a server that is not under a contract. It is refused while a prepaid monthly term
is active. A server ordered from the catalog is under a contract: end that one with
"metalhost baremetal contract end NAME".

The server is switched off and the data on its disks is lost.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			name := qualifyName(args[0], "bare-metal-instances/")
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			// The API answers a release of a server it does not know with success, so a mistyped name
			// would read as released while the server goes on costing money.
			if _, err := client.GetBareMetalInstance(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalInstanceRequest{Name: name})); err != nil {
				if connect.CodeOf(err) != connect.CodeNotFound {
					return err
				}
				return &exitError{code: exitNotFound, cause: err, message: fmt.Sprintf(
					"nothing was released: the server %s was not found. See your servers with `metalhost baremetal list`", name)}
			}
			if err := confirm(cmd, yes, fmt.Sprintf("%s is switched off and the data on its disks is lost for good. Release it?", lastSegment(name))); err != nil {
				return err
			}
			if _, err := client.ReleaseBareMetalInstance(cmd.Context(), connect.NewRequest(&baremetalv1.ReleaseBareMetalInstanceRequest{
				Name: name,
			})); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Released %s\n", name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}

func bmRenewCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	var key string
	cmd := &cobra.Command{
		Use:   "renew NAME",
		Short: "Renew a prepaid server without a contract now",
		Long: `Renew a prepaid server without a contract. The new term is as long as the last one and starts
when that one ends. All of it is paid from your wallet at once.

The length and the price are shown first. At a terminal the command then asks before you pay.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			name := qualifyName(args[0], serverPrefix)
			got, err := client.GetBareMetalInstance(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalInstanceRequest{Name: name}))
			if err != nil {
				return err
			}
			notice, question, err := renewalTexts(got.Msg.GetInstance(), time.Now())
			if err != nil {
				return err
			}
			if key != "" {
				notice += " If the renewal with this idempotency key already went through, nothing more is paid."
			}
			if err := askAtTerminal(cmd, yes, notice, question); err != nil {
				return err
			}
			req := connect.NewRequest(&baremetalv1.RenewBareMetalNowRequest{Name: name})
			sent := renewalKey(cmd, key, got.Msg.GetInstance().GetCommitmentEndAtUnix())
			req.Header().Set("Idempotency-Key", sent)
			resp, err := client.RenewBareMetalNow(cmd.Context(), req)
			if err != nil {
				return unknownWithKey(err, lastSegment(name)+" was renewed", sent)
			}
			return ctx.write(resp.Msg)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "key of an earlier attempt, to finish that one instead of paying for another term (made and printed when left out)")
	return cmd
}

// renewalTexts say what renewing a server buys, and ask for it. The API gives the server's monthly
// price, but neither the discount for the term nor the price of the addresses, so the amount is not
// exact.
func renewalTexts(s *baremetalv1.BareMetalInstance, now time.Time) (notice, question string, err error) {
	server := lastSegment(s.GetName())
	var months int64
	switch s.GetBillingMode() {
	case computev1.BillingMode_BILLING_MODE_HOURLY:
		return "", "", refuse("nothing was renewed: %s is billed by the hour, so it has no prepaid term to renew", server)
	case computev1.BillingMode_BILLING_MODE_COMMITTED:
		return "", "", refuse("nothing was renewed: %s is under a contract, which goes on without this. See it with `metalhost baremetal contract get %s`", server, server)
	case computev1.BillingMode_BILLING_MODE_MONTHLY_1:
		months = 1
	case computev1.BillingMode_BILLING_MODE_MONTHLY_3:
		months = 3
	case computev1.BillingMode_BILLING_MODE_MONTHLY_6:
		months = 6
	case computev1.BillingMode_BILLING_MODE_MONTHLY_12:
		months = 12
	}
	start := "from now"
	if end := time.Unix(s.GetCommitmentEndAtUnix(), 0); end.After(now) {
		start = "from the end of its current term on " + end.UTC().Format(time.DateOnly)
	}
	monthly := s.GetMonthlyPriceMinor()
	if months == 0 || monthly <= 0 {
		return fmt.Sprintf("%s is renewed for another term, %s. The whole term is paid from your wallet now.", server, start),
			fmt.Sprintf("Renew %s and pay for the whole term now?", server), nil
	}
	length := "1 month"
	if months > 1 {
		length = fmt.Sprintf("%d months", months)
	}
	about := output.Money(months*monthly, s.GetCurrency())
	notice = fmt.Sprintf("%s is renewed for %s, %s. The whole term is paid from your wallet now: about %s at %s a month, before any discount for the term",
		server, length, start, about, output.Money(monthly, s.GetCurrency()))
	if s.GetPublicIpv4Cidr() != "" {
		notice += " and without its public IPv4 addresses, which are paid as well"
	}
	return notice + ".", fmt.Sprintf("Renew %s for %s and pay about %s now?", server, length, about), nil
}

// notForCatalogServers and ownBootOnlyLong describe the commands that pick what a server boots from.
// The API refuses them on a server it installed from the catalog; other servers still take them.
const (
	notForCatalogServers = "not for servers installed from the catalog"
	isoLong              = `The library holds the install ISOs of your organization. Install a VM from one with
"metalhost vm create --install-iso", or mount one on a server with "iso attach".

"iso attach" is refused on a server installed from the catalog, which boots the operating system it
was installed with. To change that one, use "metalhost baremetal reinstall NAME".`
	ownBootOnlyLong = `These commands choose what a server boots from. They are refused on a server installed from
the catalog, which boots the operating system it was installed with. To change that one, use
"metalhost baremetal reinstall NAME".`
)

// --- BMC operations -----------------------------------------------------------------------

func bmPowerCommand(opts *rootOptions) *cobra.Command {
	var action string
	cmd := &cobra.Command{
		Use:   "power NAME",
		Short: "Switch a server on or off, or restart it (off cuts the power at once)",
		Long: `Switch a server on or off, or restart it, through its remote management and not its operating system.

"--action off" cuts the power at once. The operating system is not asked to shut down, and what
it has not written to its disks is lost. For a clean shutdown or restart, sign in to the server
and use the operating system, for example "sudo poweroff" or "sudo reboot".

The command does not ask first. "--action on" switches the server on again. A server that is off
is billed as before.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			act, err := parseBareMetalPowerAction(action)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.SetBareMetalPower(cmd.Context(), connect.NewRequest(&baremetalv1.SetBareMetalPowerRequest{
				Name:   qualifyName(args[0], "bare-metal-instances/"),
				Action: act,
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
	cmd.Flags().StringVar(&action, "action", "", "on, off (cuts the power at once) or reboot (required)")
	_ = cmd.MarkFlagRequired("action")
	return cmd
}

func bmReinstallCommand(opts *rootOptions) *cobra.Command {
	var (
		osImage, customImageURL, hostname, linuxUser, userData, userDataFile string
		sshKeyNames                                                          []string
		removeUserData, yes                                                  bool
	)
	cmd := &cobra.Command{
		Use:   "reinstall NAME",
		Short: "Reinstall the OS on a lease (wipes the OS disk)",
		Long: `Reinstall the operating system of a server. This wipes the disk it is installed on.

What you leave out stays as it was: the operating system, hostname, login user and SSH keys. A
stored setup script runs again, unless you give another one or --remove-user-data.`,
		Args: cobra.ExactArgs(1),
		Example: examples(`
  metalhost baremetal reinstall web-1
  metalhost baremetal reinstall web-1 --os-image debian-12 --user debian --ssh-key-name laptop`),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("user-data-file") {
				if userData, err = readSetupScript(userDataFile, "changed"); err != nil {
					return err
				}
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			name := qualifyName(args[0], "bare-metal-instances/")
			keys, err := reinstallSSHKeys(cmd, client, name, sshKeyNames)
			if err != nil {
				return err
			}
			if err := confirmDestructive(cmd, yes, "Reinstall (wipes the OS disk on)", name); err != nil {
				return err
			}
			resp, err := client.ReinstallBareMetal(cmd.Context(), connect.NewRequest(&baremetalv1.ReinstallBareMetalRequest{
				Name:           name,
				OsImage:        osImage,
				CustomImageUrl: customImageURL,
				Hostname:       hostname,
				LinuxUsername:  linuxUser,
				SshKeyNames:    keys,
				UserData:       userData,
				RemoveUserData: removeUserData,
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
	cmd.Flags().StringVar(&osImage, "os-image", "", "image id of the new operating system, like debian-12 for Debian 12 (empty keeps the current one). \"metalhost vm image list\" lists the images, and the reinstall page of the web app shows the systems on offer")
	cmd.Flags().StringVar(&customImageURL, "custom-image-url", "", "direct image URL (overrides --os-image; "+notForCatalogServers+")")
	cmd.Flags().StringVar(&hostname, "hostname", "", "cloud-init hostname override")
	cmd.Flags().StringVar(&linuxUser, "user", "", "cloud-init login username override")
	cmd.Flags().StringSliceVar(&sshKeyNames, "ssh-key-name", nil, "SSH key of the server's project that may log in, by its name from metalhost get ssh-key (repeatable)")
	cmd.Flags().StringVar(&userData, "user-data", "", "new setup script (cloud-init user data), as the text itself")
	cmd.Flags().StringVar(&userDataFile, "user-data-file", "", "file with a new setup script (cloud-init user data)")
	cmd.Flags().BoolVar(&removeUserData, "remove-user-data", false, "delete the stored setup script, so that this reinstall and later ones run none")
	cmd.MarkFlagsMutuallyExclusive("user-data", "user-data-file", "remove-user-data")
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}

// reinstallSSHKeys completes the names of the SSH keys for a reinstall. A name without its project is
// of the server's own one, which need not be the active one, so the server is read for it.
func reinstallSSHKeys(cmd *cobra.Command, client baremetalv1connect.BareMetalServiceClient, server string, names []string) ([]string, error) {
	project := ""
	for _, name := range names {
		switch {
		case strings.TrimSpace(name) == "":
			// Left out, the server would be reinstalled with the keys it has.
			return nil, refuse("nothing was changed: --ssh-key-name was given an empty name")
		case project == "" && !strings.Contains(name, "/"):
			resp, err := client.GetBareMetalInstance(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalInstanceRequest{Name: server}))
			if err != nil {
				return nil, err
			}
			project = resp.Msg.GetInstance().GetProjectName()
		}
	}
	return qualifySSHKeys(names, project), nil
}

func bmConsoleCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "console NAME",
		Short: "Open a short-lived console address",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.GetBareMetalConsoleURL(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalConsoleURLRequest{
				Name: qualifyName(args[0], "bare-metal-instances/"),
			}))
			if err != nil {
				return err
			}
			if err := ctx.write(resp.Msg); err != nil {
				return err
			}
			if ctx.tableFormat() && resp.Msg.GetViewerUrl() != "" {
				fmt.Fprintln(cmd.OutOrStdout(), "\nOpen viewerUrl in a browser within 60 seconds. It works once.")
			}
			return nil
		},
	}
}

func bmRescueCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "rescue", Short: "Start or leave the rescue system of a server (" + notForCatalogServers + ")", Long: ownBootOnlyLong}

	var yes bool
	var rescueImageURL string
	enter := &cobra.Command{
		Use:   "enter NAME",
		Short: "Restart a server into the rescue system",
		Long:  ownBootOnlyLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			name := qualifyName(args[0], serverPrefix)
			if err := askToRestart(cmd, yes, name, "into the rescue system"); err != nil {
				return err
			}
			resp, err := client.EnterBareMetalRescueMode(cmd.Context(), connect.NewRequest(&baremetalv1.EnterBareMetalRescueModeRequest{
				Name:           name,
				RescueImageUrl: rescueImageURL,
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
	enter.Flags().StringVar(&rescueImageURL, "rescue-image-url", "", "override the rescue image URL (defaults to the DC's configured image)")

	exit := &cobra.Command{
		Use:   "exit NAME",
		Short: "Leave the rescue system: restart a server from its own disk",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			name := qualifyName(args[0], serverPrefix)
			if err := askToRestart(cmd, yes, name, "from its own disk"); err != nil {
				return err
			}
			resp, err := client.ExitBareMetalRescueMode(cmd.Context(), connect.NewRequest(&baremetalv1.ExitBareMetalRescueModeRequest{Name: name}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
	for _, c := range []*cobra.Command{enter, exit} {
		c.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	}
	cmd.AddCommand(enter, exit)
	return cmd
}

// askToRestart is for the commands that restart a server through its remote management.
func askToRestart(cmd *cobra.Command, yes bool, name, from string) error {
	server := lastSegment(name)
	return askAtTerminal(cmd, yes,
		fmt.Sprintf("%s is restarted at once, %s. Its operating system is not asked to shut down, and what it has not written to its disks is lost.", server, from),
		fmt.Sprintf("Restart %s now?", server))
}

func bmBootDeviceCommand(opts *rootOptions) *cobra.Command {
	var device string
	var yes bool
	cmd := &cobra.Command{
		Use:   "boot-device NAME",
		Short: "Restart a server from another device once: disk, cdrom or pxe (" + notForCatalogServers + ")",
		Long:  ownBootOnlyLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			dev, err := parseBareMetalBootDevice(device)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			name := qualifyName(args[0], serverPrefix)
			from := map[baremetalv1.BareMetalBootDevice]string{
				baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_DISK:  "from its own disk",
				baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_CDROM: "from the attached ISO",
				baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_PXE:   "from the network",
			}[dev]
			if err := askToRestart(cmd, yes, name, from); err != nil {
				return err
			}
			resp, err := client.SetBareMetalBootDevice(cmd.Context(), connect.NewRequest(&baremetalv1.SetBareMetalBootDeviceRequest{
				Name:   name,
				Device: dev,
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
	cmd.Flags().StringVar(&device, "device", "", "disk | cdrom | pxe (required)")
	_ = cmd.MarkFlagRequired("device")
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}

// --- ISO library (bring-your-own-OS) ------------------------------------------------------

func bmISOCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "iso", Short: "Manage the organization's install ISOs, for VMs and servers, and mount one on a server", Long: isoLong}
	cmd.AddCommand(
		bmISOListCommand(opts),
		bmISOUploadURLCommand(opts),
		bmISOFromURLCommand(opts),
		bmISODeleteCommand(opts),
		bmISOAttachCommand(opts),
		bmISODetachCommand(opts),
		bmISOStatusCommand(opts),
	)
	return cmd
}

func bmISOListCommand(opts *rootOptions) *cobra.Command {
	var project string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the org's uploaded install ISOs",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.ListBareMetalISOs(cmd.Context(), connect.NewRequest(&baremetalv1.ListBareMetalISOsRequest{
				ProjectName: projectName,
			}))
			if err != nil {
				return err
			}
			return ctx.write(resp.Msg)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project whose org owns the library (defaults to active profile project)")
	return cmd
}

func bmISOUploadURLCommand(opts *rootOptions) *cobra.Command {
	var project, filename string
	cmd := &cobra.Command{
		Use:   "upload-url",
		Short: "Get a presigned PUT URL to upload an install ISO",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.CreateBareMetalISOUploadURL(cmd.Context(), connect.NewRequest(&baremetalv1.CreateBareMetalISOUploadURLRequest{
				ProjectName: projectName,
				Filename:    filename,
			}))
			if err != nil {
				return err
			}
			return ctx.write(resp.Msg)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project whose org owns the library (defaults to active profile project)")
	cmd.Flags().StringVar(&filename, "filename", "", "ISO filename, e.g. proxmox-ve-8.iso (required)")
	_ = cmd.MarkFlagRequired("filename")
	return cmd
}

func bmISOFromURLCommand(opts *rootOptions) *cobra.Command {
	var project, url, filename string
	cmd := &cobra.Command{
		Use:   "from-url",
		Short: "Import an ISO into the library by URL (fetched server-side)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.CreateBareMetalISOFromURL(cmd.Context(), connect.NewRequest(&baremetalv1.CreateBareMetalISOFromURLRequest{
				ProjectName: projectName,
				Url:         url,
				Filename:    filename,
			}))
			if err != nil {
				return err
			}
			return ctx.write(resp.Msg)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project whose org owns the library (defaults to active profile project)")
	cmd.Flags().StringVar(&url, "url", "", "public HTTPS URL to the ISO (required)")
	cmd.Flags().StringVar(&filename, "filename", "", "filename override (defaults to the URL basename)")
	_ = cmd.MarkFlagRequired("url")
	return cmd
}

func bmISODeleteCommand(opts *rootOptions) *cobra.Command {
	var project, objectKey string
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete an ISO from the library",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			if err := askAtTerminal(cmd, yes, "", fmt.Sprintf("Delete ISO %s for good?", objectKey)); err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			if _, err := client.DeleteBareMetalISO(cmd.Context(), connect.NewRequest(&baremetalv1.DeleteBareMetalISORequest{
				ProjectName: projectName,
				ObjectKey:   objectKey,
			})); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted ISO %s\n", objectKey)
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project whose org owns the library (defaults to active profile project)")
	cmd.Flags().StringVar(&objectKey, "object-key", "", `the ISO: its file name or object key, from "metalhost baremetal iso list" (required)`)
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	_ = cmd.MarkFlagRequired("object-key")
	return cmd
}

func bmISOAttachCommand(opts *rootOptions) *cobra.Command {
	var objectKey string
	cmd := &cobra.Command{
		Use:   "attach NAME",
		Short: "Mount a library ISO as the host's BMC virtual CD (" + notForCatalogServers + ")",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.AttachBareMetalISO(cmd.Context(), connect.NewRequest(&baremetalv1.AttachBareMetalISORequest{
				Name:      qualifyName(args[0], "bare-metal-instances/"),
				ObjectKey: objectKey,
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
	cmd.Flags().StringVar(&objectKey, "object-key", "", `the ISO: its file name or object key, from "metalhost baremetal iso list" (required)`)
	_ = cmd.MarkFlagRequired("object-key")
	return cmd
}

func bmISODetachCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "detach NAME",
		Short: "Eject any mounted virtual media",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.DetachBareMetalISO(cmd.Context(), connect.NewRequest(&baremetalv1.DetachBareMetalISORequest{
				Name: qualifyName(args[0], "bare-metal-instances/"),
			}))
			if err != nil {
				return err
			}
			return ctx.write(unwrapSingleResource(resp.Msg))
		},
	}
}

func bmISOStatusCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "status NAME",
		Short: "Show the host's current virtual-media mount state",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			client, err := ctx.bareMetalClient()
			if err != nil {
				return err
			}
			resp, err := client.GetBareMetalVirtualMedia(cmd.Context(), connect.NewRequest(&baremetalv1.GetBareMetalVirtualMediaRequest{
				Name: qualifyName(args[0], "bare-metal-instances/"),
			}))
			if err != nil {
				return err
			}
			return ctx.write(resp.Msg)
		},
	}
}

// --- enum parsers -------------------------------------------------------------------------

func parseBareMetalPowerAction(raw string) (baremetalv1.BareMetalPowerAction, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on":
		return baremetalv1.BareMetalPowerAction_BARE_METAL_POWER_ACTION_ON, nil
	case "off":
		return baremetalv1.BareMetalPowerAction_BARE_METAL_POWER_ACTION_OFF, nil
	case "reboot", "restart", "cycle":
		return baremetalv1.BareMetalPowerAction_BARE_METAL_POWER_ACTION_REBOOT, nil
	default:
		return baremetalv1.BareMetalPowerAction_BARE_METAL_POWER_ACTION_UNSPECIFIED,
			fmt.Errorf("invalid --action %q: want on, off, or reboot", raw)
	}
}

func parseBareMetalBootDevice(raw string) (baremetalv1.BareMetalBootDevice, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "disk":
		return baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_DISK, nil
	case "cdrom", "cd", "iso":
		return baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_CDROM, nil
	case "pxe", "net", "network":
		return baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_PXE, nil
	default:
		return baremetalv1.BareMetalBootDevice_BARE_METAL_BOOT_DEVICE_UNSPECIFIED,
			fmt.Errorf("invalid --device %q: want disk, cdrom, or pxe", raw)
	}
}
