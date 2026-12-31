package command

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	catalogv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
)

func newComputeCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "vm",
		Aliases: []string{"vms", "compute"},
		Short:   "Manage virtual machines",
		Example: examples(`
  metalhost vm list
  metalhost vm list --deleted
  metalhost vm get virtual-machines/ID
  metalhost vm image list
  metalhost vm create --vcpus 4 --ram-gib 16 --cpu-class cascadelake \
      --image ubuntu-24-04 --disk-size-gib 40 --ssh-key-name laptop
  metalhost vm apply -f vm.yaml
  metalhost vm delete virtual-machines/ID`),
	}
	cmd.AddCommand(newVMCommands(opts)...)
	cmd.AddCommand(newSSHKeyCommands(opts))
	return cmd
}

func newVMCommands(opts *rootOptions) []*cobra.Command {
	var pages pageFlags
	var project string
	var deleted bool
	list := &cobra.Command{
		Use: "list", Short: "List VMs, or the ones that were deleted with --deleted",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			projectName, err := requireProject(ctx, project)
			if err != nil {
				return err
			}
			client, err := ctx.computeClient()
			if err != nil {
				return err
			}
			if deleted {
				return listDeletedVMs(cmd, ctx, client, &computev1.ListDeletedVirtualMachinesRequest{ProjectName: projectName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
			}
			return doList(cmd, ctx, client.ListVirtualMachines, &computev1.ListVirtualMachinesRequest{ProjectName: projectName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
		},
	}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&project, "project", "", "project")
	list.Flags().BoolVar(&deleted, "deleted", false, "show the project's deleted VMs, with their addresses and what they cost")

	get := &cobra.Command{Use: "get NAME", Short: "Get VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.GetVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.GetVirtualMachineRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}

	var (
		createProject, region                    string
		image, bootURL, bootDiskName, installISO string
		gpuModel                                 string
		sshKey, userData, hostname               string
		linuxUser, password                      string
		network, billingModeRaw, cpuClass        string
		publicIPName, createKey                  string
		publicIPGeneration                       int64
		privateOnly, allowSSH                    bool
		securityGroups                           []string
		sshKeyNames, labelPairs, annotationPairs []string
		diskSize, vcpus, ramGib, gpuCount        int32
		passwordStdin                            bool
		autorenew, assignPubIPv4, sudo, yes      bool
	)
	create := &cobra.Command{Use: "create", Short: "Create a VM", Long: `Create a VM from flags. For more than one login user, use "metalhost vm apply -f".

A VM is billed by the hour unless --billing-mode is a monthly one. A monthly VM is paid for in
advance: the price of the whole term is shown, and charged when the VM is created.

To log in to the VM, give an SSH key (--ssh-key-name or --ssh-key) or a password.

With --install-iso you install the operating system yourself. The VM gets an empty boot disk of
--disk-size-gib and your ISO in its CD-ROM drive, and starts from the ISO for as long as the disk has
no system. Install it in the graphical console: on the VM's page in the web app, or with
"metalhost vm console NAME --type vnc". Then unmount the ISO in the VM and eject it with
"metalhost vm eject-iso NAME". The installer creates the users: an SSH key, a password and --user-data
are used only if the installed system runs cloud-init. An ISO that needs UEFI starts only in a
datacenter that offers it, and Windows is not supported. The ISO may have to be copied to the
datacenter first, so --wait waits for up to an hour.

SSH (TCP port 22) of a new VM is open to every address, by an ordinary firewall rule that you can
delete. With --allow-ssh=false the VM starts without that rule, and "metalhost firewall create" opens
the port for your own address. A VM with --private-only never has the rule.`, Example: examples(`
  metalhost vm create --vcpus 4 --ram-gib 16 --cpu-class cascadelake \
      --image ubuntu-24-04 --disk-size-gib 40 --ssh-key-name laptop
  metalhost catalog capacity    # the CPU classes
  metalhost vm image list       # the images
  metalhost baremetal iso list  # the ISOs
  metalhost vm create --hostname web-1 --vcpus 4 --ram-gib 16 --cpu-class cascadelake \
      --install-iso installer.iso --disk-size-gib 40
  metalhost catalog pricing quote --vcpus 4 --ram-gib 16 --cpu-class cascadelake --boot-disk-gib 40`), RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, createProject)
		if err != nil {
			return err
		}
		if region == "" {
			region = ctx.profile.Region
		}
		billingMode, err := parseBillingMode(billingModeRaw)
		if err != nil {
			return err
		}
		if vcpus <= 0 || ramGib <= 0 || cpuClass == "" {
			return refuse("--vcpus, --ram-gib, and --cpu-class are required (`metalhost catalog capacity` lists the CPU classes)")
		}

		// Boot source: exactly one of --image (catalog id) / --boot-url (raw URL) / --boot-disk-name
		// (pre-existing Disk) / --install-iso (library ISO). All but the disk need a --disk-size-gib.
		boot := &computev1.VMBootSpec{}
		bootSources := 0
		if image != "" {
			boot.Image, boot.DiskGib, bootSources = image, diskSize, bootSources+1
		}
		if bootURL != "" {
			boot.ImageUrl, boot.DiskGib, bootSources = bootURL, diskSize, bootSources+1
		}
		if bootDiskName != "" {
			boot.DiskName, bootSources = bootDiskName, bootSources+1
		}
		if installISO != "" {
			boot.InstallIso, boot.DiskGib, bootSources = installISO, diskSize, bootSources+1
		}
		if bootSources > 1 {
			return refuse("specify at most one of --image, --boot-url, --boot-disk-name, or --install-iso")
		}
		if bootSources == 0 {
			return errNoBootSource("--image (see `metalhost vm image list`), --boot-url, --boot-disk-name or --install-iso")
		}
		if bootDiskName == "" && diskSize < 1 {
			return refuse("--disk-size-gib must be at least 1 when using --image/--boot-url/--install-iso")
		}

		if privateOnly && (assignPubIPv4 || publicIPName != "") {
			return refuse("--private-only cannot be combined with --assign-public-ipv4 or --public-ip")
		}
		if assignPubIPv4 && publicIPName != "" {
			return refuse("use either --assign-public-ipv4 (new address) or --public-ip (reserved address), not both")
		}
		if privateOnly && allowSSH && cmd.Flags().Changed("allow-ssh") {
			return refuse("--allow-ssh cannot be combined with --private-only: nothing outside the private network reaches such a VM")
		}
		readGeneration := publicIPName != "" && !cmd.Flags().Changed("public-ip-generation")
		if publicIPName != "" && !readGeneration && publicIPGeneration < 1 {
			return refuse("--public-ip-generation must be at least 1 (without it, the command reads the current one)")
		}

		if passwordStdin {
			if password, err = passwordFrom(cmd.InOrStdin()); err != nil {
				return err
			}
		}
		if readGeneration {
			if publicIPGeneration, err = publicIPGenerationNow(cmd, ctx, publicIPName); err != nil {
				return err
			}
		}

		computeSpec := &computev1.VMComputeSpec{Vcpus: vcpus, RamGib: ramGib, CpuClass: cpuClass}
		if gpuModel != "" || gpuCount > 0 {
			computeSpec.Gpu = &computev1.GPUSpec{Model: gpuModel, Count: gpuCount}
		}

		// One login user from the flags; `vm apply -f` covers the multi-user case. A user is added
		// only when there's something to log in with (name/keys/password).
		var users []*computev1.UserSpec
		if linuxUser != "" || password != "" || sshKey != "" || len(sshKeyNames) > 0 {
			name := linuxUser
			if name == "" {
				name = "ubuntu"
			}
			users = append(users, &computev1.UserSpec{
				Name: name, Password: password, Sudo: sudo, SshKeys: sshKeyNames, SshPubkey: sshKey,
			})
		}

		manifest := &computev1.VirtualMachineManifest{
			ApiVersion: "compute.metalhost.io/v1",
			Kind:       "VirtualMachine",
			Metadata: &computev1.VirtualMachineMetadata{
				Name:        hostname,
				Project:     projectName,
				Labels:      stringMapFromPairs(labelPairs),
				Annotations: stringMapFromPairs(annotationPairs),
			},
			Spec: &computev1.VirtualMachineSpec{
				Region:  region,
				Compute: computeSpec,
				Boot:    boot,
				Network: &computev1.VMNetworkSpec{
					Network:                    network,
					PublicIpv4:                 assignPubIPv4,
					PublicIpName:               publicIPName,
					ExpectedPublicIpGeneration: publicIPGeneration,
					PrivateOnly:                privateOnly,
					SecurityGroups:             securityGroups,
				},
				Users:     users,
				CloudInit: userData,
				Billing:   &computev1.VMBillingSpec{Mode: billingMode, Autorenew: autorenew},
			},
		}

		if cmd.Flags().Changed("allow-ssh") {
			manifest.Spec.Network.AllowSsh = &allowSSH
		}

		prepareISOInstall(cmd, ctx, manifest.GetSpec())
		if err := approvePurchase(cmd, ctx, yes, manifest); err != nil {
			return err
		}
		return createVM(cmd, ctx, manifest, createVMKey(cmd, manifest, createKey))
	}}
	create.Flags().StringVar(&createProject, "project", "", "project (defaults to active profile project)")
	create.Flags().StringVar(&region, "region", "", "datacenter, e.g. datacenters/us-dal-1 (defaults to profile region)")
	create.Flags().Int32Var(&vcpus, "vcpus", 0, "vCPU count (required)")
	create.Flags().Int32Var(&ramGib, "ram-gib", 0, "RAM GiB (required)")
	create.Flags().StringVar(&cpuClass, "cpu-class", "", "CPU class, e.g. cascadelake (required; \"metalhost catalog capacity\" lists them)")
	create.Flags().StringVar(&gpuModel, "gpu-model", "", "GPU model for whole-GPU passthrough, e.g. rtx4090")
	create.Flags().Int32Var(&gpuCount, "gpu-count", 0, "number of GPUs to attach (with --gpu-model)")
	create.Flags().StringVar(&image, "image", "", "image to install, e.g. ubuntu-24-04 (\"metalhost vm image list\" lists them; alternative to --boot-url)")
	create.Flags().StringVar(&bootURL, "boot-url", "", "address of a raw boot image to install instead of --image")
	create.Flags().StringVar(&bootDiskName, "boot-disk-name", "", "start from an existing disk")
	create.Flags().StringVar(&installISO, "install-iso", "", "install the operating system yourself from this ISO: its file name or object key, from \"metalhost baremetal iso list\"")
	create.Flags().Int32Var(&diskSize, "disk-size-gib", 0, "boot disk size GiB (required with --image/--boot-url/--install-iso)")
	create.Flags().StringVar(&hostname, "hostname", "", "VM hostname (DNS-1123 label, ≤63 chars; defaults to a UUID slug)")
	create.Flags().BoolVar(&assignPubIPv4, "assign-public-ipv4", false, "allocate a public IPv4 from the DC pool")
	create.Flags().StringVar(&network, "network", "", "network to join, from \"metalhost network list\" (defaults to the project's default network)")
	create.Flags().StringVar(&publicIPName, "public-ip", "", "attach a reserved public IP (from \"metalhost public-ip list\") instead of allocating a new one")
	create.Flags().Int64Var(&publicIPGeneration, "public-ip-generation", 0, "generation of --public-ip that you expect, to retry a create (defaults to the current one)")
	create.Flags().StringVar(&createKey, "idempotency-key", "", "reuse this key to retry a create whose result is not known; it does not create a second VM (a new key is made for each create)")
	create.Flags().BoolVar(&privateOnly, "private-only", false, "no public IPv4 address; reachable only on the private network")
	create.Flags().BoolVar(&allowSSH, "allow-ssh", true, "open SSH (TCP port 22) to every address; false leaves out that firewall rule")
	create.Flags().StringSliceVar(&securityGroups, "security-group", nil, "security group to apply (repeatable)")
	create.Flags().StringVar(&linuxUser, "user", "", "login username to create (default ubuntu when keys/password given)")
	create.Flags().StringVar(&password, "password", "", "login password for --user. It stays in your shell history: to avoid that, use --password-stdin")
	create.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the login password for --user from standard input")
	create.MarkFlagsMutuallyExclusive("password", "password-stdin")
	create.Flags().BoolVar(&sudo, "sudo", true, "grant the user passwordless sudo")
	create.Flags().StringVar(&sshKey, "ssh-key", "", "OpenSSH public key line (inline; alternative to --ssh-key-name)")
	create.Flags().StringSliceVar(&sshKeyNames, "ssh-key-name", nil, "registered SSH key, from \"metalhost vm ssh-key list\" (repeatable)")
	create.Flags().StringVar(&userData, "user-data", "", "cloud-init user-data, as the text itself (#cloud-config YAML). The login user from --user is added to it when it has a password or an SSH key; a MIME multipart document cannot be combined with one")
	create.Flags().StringVar(&billingModeRaw, "billing-mode", "", "BILLING_MODE_HOURLY (default), BILLING_MODE_MONTHLY_1, monthly-3, monthly-6, monthly-12")
	create.Flags().BoolVar(&autorenew, "autorenew", false, "auto-renew prepaid monthly term (ignored for hourly billing)")
	create.Flags().StringSliceVar(&labelPairs, "label", nil, "labels as key=value (repeatable)")
	create.Flags().StringSliceVar(&annotationPairs, "annotation", nil, "annotations as key=value (repeatable)")
	create.Flags().BoolVar(&yes, "yes", false, "pay for a monthly VM without asking")

	return []*cobra.Command{
		list, get, create, vmApplyCommand(opts), vmImageCommand(opts),
		vmDeleteCommand(opts),
		vmStartCommand(opts),
		vmStopCommand(opts),
		vmRestartCommand(opts),
		vmResizeCommand(opts),
		vmReimageCommand(opts),
		vmEjectISOCommand(opts),
		vmCloneCommand(opts),
		vmConsoleCommand(opts),
		vmMetricsCommand(opts),
		vmAutorenewCommand(opts),
		vmRenewNowCommand(opts),
		vmSnapshotCommand(opts),
		vmFromBackupCommand(opts),
	}
}

func vmResizeCommand(opts *rootOptions) *cobra.Command {
	var (
		vcpus, ramGib int32
		cpuClass, key string
		yes           bool
	)
	cmd := &cobra.Command{Use: "resize NAME", Short: "Change the vCPUs and RAM of a VM", Long: `Change the vCPUs and RAM of a VM.

A running VM is stopped, resized and started again, so it is offline for a short time.

A VM that is paid for in advance can only grow until its term ends. The larger size is charged at
once, for the rest of the term. The amount is shown first.

A resize cannot move the VM to another CPU class. To change the class, back up the VM and restore
the backup into a new VM:

  metalhost vm backup create --vm NAME --display-name BACKUP_NAME
  metalhost vm from-backup --snapshot BACKUP --cpu-class CLASS --display-name NEW_NAME`, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		if vcpus <= 0 || ramGib <= 0 {
			return refuse("--vcpus and --ram-gib are required")
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		if cpuClass == "" {
			vm, err := client.GetVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.GetVirtualMachineRequest{Name: args[0]}))
			if err != nil {
				return err
			}
			if cpuClass = vm.Msg.GetVirtualMachine().GetCpuClass(); cpuClass == "" {
				return refuse("nothing was sent: this VM does not say its CPU class. Give it with --cpu-class")
			}
		}
		quote, err := client.QuoteVirtualMachineResize(cmd.Context(), connect.NewRequest(&computev1.QuoteVirtualMachineResizeRequest{Name: args[0], Vcpus: vcpus, RamGib: ramGib}))
		if err != nil {
			err = withoutPrice(cmd, yes, err)
		} else {
			err = approveUpgrade(cmd, yes, quote.Msg.GetDueNowMinor(), quote.Msg.GetCurrency(), quote.Msg.GetTermEndUnix(), restartNotice(cmd, client, args[0]))
		}
		if err != nil {
			return err
		}
		key := retryKey(cmd, key, "resize")
		resp, err := client.ResizeVirtualMachine(cmd.Context(), backupRequest(&computev1.ResizeVirtualMachineRequest{
			Name:     args[0],
			Vcpus:    vcpus,
			RamGib:   ramGib,
			CpuClass: cpuClass,
		}, key))
		if err != nil {
			return unknownWithKey(err, "the VM is being resized", key)
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().Int32Var(&vcpus, "vcpus", 0, "new vCPU count (required)")
	cmd.Flags().Int32Var(&ramGib, "ram-gib", 0, "new RAM GiB (required)")
	cmd.Flags().StringVar(&cpuClass, "cpu-class", "", "CPU class that the VM has now (it cannot be changed; defaults to that class)")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "reuse this key to retry the same resize")
	cmd.Flags().BoolVar(&yes, "yes", false, "pay for the larger size without asking")
	return cmd
}

func vmReimageCommand(opts *rootOptions) *cobra.Command {
	var bootURL, token string
	cmd := &cobra.Command{Use: "reimage NAME", Short: "Reimage a VM (destroys data — requires confirmation token)", Long: `Install the system of a VM again. Everything on its boot disk is lost.

Stop the VM first ("metalhost vm stop NAME"). It stays stopped afterwards; start it when the
reimage is done.

A VM that was installed from an ISO cannot be reimaged. Create a new one instead.`, Example: examples(`
  metalhost vm reimage virtual-machines/ID --confirm REIMAGE/virtual-machines/ID --wait`), Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.ReimageVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.ReimageVirtualMachineRequest{
			Name:              args[0],
			BootImageUrl:      bootURL,
			ConfirmationToken: token,
		}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().StringVar(&bootURL, "boot-url", "", "address of a raw boot image (default: what the VM was installed from)")
	cmd.Flags().StringVar(&token, "confirm", "", "confirmation token — must be REIMAGE/<vm-resource-name>")
	return cmd
}

func vmCloneCommand(opts *rootOptions) *cobra.Command {
	var src, displayName, key string
	var labelPairs, annotationPairs []string
	cmd := &cobra.Command{Use: "clone", Short: "Create a new VM from a copy of a VM's boot disk", Long: `Create a new VM with the size, network and firewall rules of another one, and a copy of its boot disk.

Data disks are not copied. To copy every disk, back up the VM and restore the backup into a new VM
("metalhost vm backup create", then "metalhost vm from-backup").

The new VM is billed by the hour, also when the original is paid for in advance. It gets a public
IPv4 address of its own when the original has one.`, Example: examples(`
  metalhost vm clone --source virtual-machines/ID --display-name web-2`), RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		key := retryKey(cmd, key, "clone")
		resp, err := client.CloneVirtualMachine(cmd.Context(), backupRequest(&computev1.CloneVirtualMachineRequest{
			SourceVmName:      src,
			TargetDisplayName: displayName,
			Labels:            stringMapFromPairs(labelPairs),
			Annotations:       stringMapFromPairs(annotationPairs),
		}, key))
		if err != nil {
			return vmCreateFailure(err, key)
		}
		return writeCreatedVM(cmd, ctx, client, resp.Msg, resp.Msg.GetOperation(), key)
	}}
	cmd.Flags().StringVar(&key, "idempotency-key", "", "reuse this key to retry the same clone; it does not create a second VM")
	cmd.Flags().StringVar(&src, "source", "", "source VM resource name (required)")
	cmd.Flags().StringVar(&displayName, "display-name", "", "display name for the clone (required)")
	cmd.Flags().StringSliceVar(&labelPairs, "label", nil, "labels for the new VM as key=value (repeatable; NOT inherited from source)")
	cmd.Flags().StringSliceVar(&annotationPairs, "annotation", nil, "annotations as key=value (repeatable; NOT inherited from source)")
	return cmd
}

func vmConsoleCommand(opts *rootOptions) *cobra.Command {
	var kind string
	cmd := &cobra.Command{Use: "console NAME", Short: "Get the address of a VM's console (serial or VNC)", Long: `Get the address of a VM's console, for a WebSocket client.

This command does not open the console itself. Connect to the address within a minute, with the
header "Authorization: Bearer API_KEY" and the API key you use here. The address works for one
connection. A serial console sends and takes plain terminal text; vnc needs a VNC client that can
connect to a WebSocket.

The web app opens the console in the browser: see the VM's page there.`, Example: examples(`
  metalhost vm console virtual-machines/ID
  metalhost vm console virtual-machines/ID --type vnc -o json`), Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		consoleType := computev1.ConsoleType_CONSOLE_TYPE_SERIAL
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "vnc":
			consoleType = computev1.ConsoleType_CONSOLE_TYPE_VNC
		case "serial":
		default:
			return refuse("--type must be serial or vnc, not %q", kind)
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.OpenConsole(cmd.Context(), connect.NewRequest(&computev1.OpenConsoleRequest{Name: args[0], Type: consoleType}))
		if err != nil {
			return err
		}
		if !ctx.tableFormat() {
			return ctx.write(resp.Msg)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), `Address:  %s
Header:   Authorization: Bearer API_KEY (the API key you use here)

Connect a WebSocket client to this address before %s UTC. It works for one connection.
`, consoleAddress(ctx.profile.Endpoint, resp.Msg.GetWebsocketPath()), utcTime(resp.Msg.GetExpiresAtUnix()))
		return err
	}}
	cmd.Flags().StringVar(&kind, "type", "serial", "serial | vnc")
	return cmd
}

func vmMetricsCommand(opts *rootOptions) *cobra.Command {
	var lookback time.Duration
	var step int32
	cmd := &cobra.Command{Use: "metrics NAME", Short: "Show a VM's CPU, memory, disk and network use", Long: `Show a VM's CPU, memory, disk and network use over the last hour, or over --since.

The table has one line for each metric. Use -o json for every sample.`, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		end := time.Now().Unix()
		start := time.Now().Add(-lookback).Unix()
		resp, err := client.GetVMMetrics(cmd.Context(), connect.NewRequest(&computev1.GetVMMetricsRequest{
			Name:          args[0],
			StartTimeUnix: start,
			EndTimeUnix:   end,
			StepSeconds:   step,
		}))
		if err != nil {
			return err
		}
		return ctx.writeRows(resp.Msg, []string{"METRIC", "UNIT", "LATEST", "MIN", "AVERAGE", "MAX", "SAMPLES", "LAST_SAMPLE(UTC)"}, metricRows(resp.Msg))
	}}
	cmd.Flags().DurationVar(&lookback, "since", time.Hour, "lookback window")
	cmd.Flags().Int32Var(&step, "step-seconds", 60, "sample step in seconds (max 3600)")
	return cmd
}

func vmAutorenewCommand(opts *rootOptions) *cobra.Command {
	var enabled bool
	cmd := &cobra.Command{Use: "autorenew NAME", Short: "Turn auto-renew of a prepaid monthly VM on or off", Example: examples(`
  metalhost vm autorenew virtual-machines/ID --enabled=true
  metalhost vm autorenew virtual-machines/ID --enabled=false`), Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("enabled") {
			return refuse("nothing was changed: say --enabled=true to turn auto-renew on, or --enabled=false to turn it off")
		}
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.SetVMAutorenew(cmd.Context(), connect.NewRequest(&computev1.SetVMAutorenewRequest{Name: args[0], Autorenew: enabled}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().BoolVar(&enabled, "enabled", false, "true to pay for another term when this one ends, false to go on by the hour (required)")
	return cmd
}

func vmRenewNowCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	var key string
	cmd := &cobra.Command{Use: "renew NAME", Short: "Pay for the next term of a prepaid monthly VM now", Long: `Pay for the next term of a prepaid monthly VM now. The new term starts when the current one ends.

Every run pays for one more term, unless the one before it failed. To retry a run whose result is
not known, pass the idempotency key it printed.`, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.GetVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.GetVirtualMachineRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		vm := resp.Msg.GetVirtualMachine()
		if !paidInAdvance(vm.GetBillingMode()) {
			return refuse("nothing was charged: %s is billed by the hour, so there is no term to renew", args[0])
		}
		shape := func() (*catalogv1.QuoteVirtualMachineRequest, error) { return renewalShape(cmd.Context(), ctx, vm) }
		notice := func(price, term string) string {
			return fmt.Sprintf("Another %s of %s costs %s before tax, charged now. The current term ends on %s.",
				term, defaultString(vm.GetHostname(), args[0]), price, utcDate(vm.GetCommitmentEndAtUnix()))
		}
		if err := approveTerm(cmd, ctx, yes, vm.GetBillingMode(), shape, notice, "Pay for another term?"); err != nil {
			return err
		}
		key := renewalKey(cmd, key, vm.GetCommitmentEndAtUnix())
		renewed, err := client.RenewVMNow(cmd.Context(), backupRequest(&computev1.RenewVMNowRequest{Name: args[0]}, key))
		if err != nil {
			return unknownWithKey(err, "the VM was renewed", key)
		}
		return ctx.write(renewed.Msg)
	}}
	cmd.Flags().BoolVar(&yes, "yes", false, "pay without asking")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "reuse this key to retry the same renewal; it does not pay for a second term")
	return cmd
}

func vmSnapshotCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "snapshot", Aliases: []string{"snapshots", "backup", "backups"}, Short: "Manage whole-VM backups"}

	var snapVM, snapDisplay, snapRequestKey string
	var snapLabelPairs, snapAnnotationPairs []string
	create := &cobra.Command{Use: "create", Short: "Back up a VM with all its disks", Example: examples(`
  metalhost vm backup create --vm virtual-machines/ID --display-name before-upgrade --wait`), RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		key := retryKey(cmd, snapRequestKey, "backup")
		resp, err := client.SnapshotVirtualMachine(cmd.Context(), backupRequest(&computev1.SnapshotVirtualMachineRequest{
			VmName:      snapVM,
			DisplayName: snapDisplay,
			Labels:      stringMapFromPairs(snapLabelPairs),
			Annotations: stringMapFromPairs(snapAnnotationPairs),
		}, key))
		if err != nil {
			return unknownWithKey(err, "the backup was started", key)
		}
		return ctx.writeWhenReady(cmd, resp.Msg, vmBackupReadiness(resp.Msg.GetSnapshot()), "the backup", "vm backup get",
			func(c context.Context, name string) (proto.Message, readiness, error) {
				resp, err := client.GetVmSnapshot(c, connect.NewRequest(&computev1.GetVmSnapshotRequest{Name: name}))
				if err != nil {
					return nil, readiness{}, err
				}
				return resp.Msg, vmBackupReadiness(resp.Msg.GetSnapshot()), nil
			})
	}}
	create.Flags().StringVar(&snapVM, "vm", "", "source VM resource name (required)")
	create.Flags().StringVar(&snapDisplay, "display-name", "", "display name for the backup (required)")
	create.Flags().StringVar(&snapRequestKey, "idempotency-key", "", "reuse this key for retries of the same capture")
	create.Flags().StringSliceVar(&snapLabelPairs, "label", nil, "labels as key=value (repeatable)")
	create.Flags().StringSliceVar(&snapAnnotationPairs, "annotation", nil, "annotations as key=value (repeatable)")
	cmd.AddCommand(create)

	var pages pageFlags
	var listProject, listSrc string
	list := &cobra.Command{Use: "list", Short: "List the VM backups of a project", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, listProject)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListVmSnapshots, &computev1.ListVmSnapshotsRequest{ProjectName: projectName, SourceVm: listSrc, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&listProject, "project", "", "project (defaults to active project)")
	list.Flags().StringVar(&listSrc, "vm", "", "only the backups of this VM")
	cmd.AddCommand(list)

	cmd.AddCommand(&cobra.Command{Use: "get NAME", Short: "Show a VM backup", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.GetVmSnapshot(cmd.Context(), connect.NewRequest(&computev1.GetVmSnapshotRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	var snapDelYes bool
	snapDelete := &cobra.Command{Use: "delete NAME", Short: "Delete a VM backup", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		if err := confirmDestructive(cmd, snapDelYes, "Delete VM backup", args[0]); err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.DeleteVmSnapshot(cmd.Context(), connect.NewRequest(&computev1.DeleteVmSnapshotRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return writeDeleted(cmd, ctx, "VM backup", args[0], resp.Msg)
	}}
	snapDelete.Flags().BoolVar(&snapDelYes, "yes", false, "skip the interactive confirmation prompt")
	cmd.AddCommand(snapDelete)

	return cmd
}

func vmFromBackupCommand(opts *rootOptions) *cobra.Command {
	var snapshot, displayName, hostname, billingModeRaw, userData, restoreRequestKey string
	var sshKeyNames []string
	var assignPubIPv4, autorenew, yes bool
	var vcpus, ramGib int32
	var cpuClass string
	cmd := &cobra.Command{Use: "from-backup", Short: "Restore every captured disk into a new, separately billed VM", Example: examples(`
  metalhost vm from-backup --snapshot BACKUP --display-name restored --wait`), RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		billingMode, err := parseBillingMode(billingModeRaw)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		request := &computev1.CreateVirtualMachineFromBackupRequest{
			VmSnapshotName:    snapshot,
			TargetDisplayName: displayName,
			Hostname:          hostname,
			Vcpus:             vcpus,
			RamGib:            ramGib,
			CpuClass:          cpuClass,
			BillingMode:       billingMode,
			Autorenew:         autorenew,
			AssignPublicIpv4:  assignPubIPv4,
			SshKeyNames:       sshKeyNames,
			UserData:          userData,
		}
		if paidInAdvance(billingMode) {
			shape := func() (*catalogv1.QuoteVirtualMachineRequest, error) {
				return restoreShape(cmd.Context(), client, request)
			}
			if err := approveTerm(cmd, ctx, yes, billingMode, shape, purchaseNotice(autorenew), purchaseQuestion); err != nil {
				return err
			}
		}
		key := retryKey(cmd, restoreRequestKey, "restore")
		resp, err := client.CreateVirtualMachineFromBackup(cmd.Context(), backupRequest(request, key))
		if err != nil {
			return vmCreateFailure(err, key)
		}
		return writeCreatedVM(cmd, ctx, client, resp.Msg, resp.Msg.GetOperation(), key)
	}}
	cmd.Flags().BoolVar(&yes, "yes", false, "pay for a monthly VM without asking")
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "the backup to restore, from \"metalhost vm backup list\" (required)")
	cmd.Flags().StringVar(&restoreRequestKey, "idempotency-key", "", "reuse this key for retries of the same restore")
	cmd.Flags().StringVar(&displayName, "display-name", "", "display name for the new VM (required)")
	cmd.Flags().StringVar(&hostname, "hostname", "", "hostname (defaults to sanitised display name)")
	cmd.Flags().Int32Var(&vcpus, "vcpus", 0, "vCPU count (default: as the VM had when it was backed up)")
	cmd.Flags().Int32Var(&ramGib, "ram-gib", 0, "RAM GiB (default: as the VM had when it was backed up)")
	cmd.Flags().StringVar(&cpuClass, "cpu-class", "", "CPU class (default: as the VM had when it was backed up; \"metalhost catalog capacity\" lists them)")
	cmd.Flags().StringVar(&billingModeRaw, "billing-mode", "", "BILLING_MODE_HOURLY (default), BILLING_MODE_MONTHLY_1, …")
	cmd.Flags().BoolVar(&autorenew, "autorenew", false, "auto-renew prepaid monthly term")
	cmd.Flags().BoolVar(&assignPubIPv4, "assign-public-ipv4", false, "attach a public IPv4")
	cmd.Flags().StringSliceVar(&sshKeyNames, "ssh-key-name", nil, "registered SSH key (repeatable)")
	cmd.Flags().StringVar(&userData, "user-data", "", "cloud-init user data override")
	return cmd
}

func vmDeleteCommand(opts *rootOptions) *cobra.Command {
	var yes, deleteDisks bool
	cmd := &cobra.Command{Use: "delete NAME", Short: "Delete VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		if !yes {
			resp, err := client.GetVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.GetVirtualMachineRequest{Name: args[0]}))
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.ErrOrStderr(), disksOfDeletedVM(cmd, ctx, resp.Msg.GetVirtualMachine(), deleteDisks))
		}
		if err := confirmDestructive(cmd, yes, "Delete VM", args[0]); err != nil {
			return err
		}
		resp, err := client.DeleteVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.DeleteVirtualMachineRequest{
			Name:                args[0],
			DeleteAttachedDisks: deleteDisks,
		}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	cmd.Flags().BoolVar(&deleteDisks, "delete-disks", false, "also delete the VM's disks (boot and data) with everything on them; without it they are kept and still billed")
	return cmd
}

func vmStartCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{Use: "start NAME", Short: "Start VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.StartVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.StartVirtualMachineRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
}

func vmStopCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{Use: "stop NAME", Short: "Stop VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.StopVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.StopVirtualMachineRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
}

func vmRestartCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{Use: "restart NAME", Short: "Restart VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.computeClient()
		if err != nil {
			return err
		}
		resp, err := client.RestartVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.RestartVirtualMachineRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
}

func parseBillingMode(raw string) (computev1.BillingMode, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return computev1.BillingMode_BILLING_MODE_UNSPECIFIED, nil
	}
	u := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(s, "-", "_"), " ", "_"))
	if v, ok := computev1.BillingMode_value[u]; ok {
		return computev1.BillingMode(v), nil
	}
	switch u {
	case "HOURLY":
		return computev1.BillingMode_BILLING_MODE_HOURLY, nil
	case "MONTHLY_1", "MONTHLY1":
		return computev1.BillingMode_BILLING_MODE_MONTHLY_1, nil
	case "MONTHLY_3", "MONTHLY3":
		return computev1.BillingMode_BILLING_MODE_MONTHLY_3, nil
	case "MONTHLY_6", "MONTHLY6":
		return computev1.BillingMode_BILLING_MODE_MONTHLY_6, nil
	case "MONTHLY_12", "MONTHLY12":
		return computev1.BillingMode_BILLING_MODE_MONTHLY_12, nil
	default:
		return 0, refuse("unknown billing mode %q (examples: BILLING_MODE_HOURLY, monthly-3)", raw)
	}
}
