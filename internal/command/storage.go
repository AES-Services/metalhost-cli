package command

import (
	"context"
	"fmt"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	storagev1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/storage/v1"
)

func newStorageCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "storage", Short: "Manage storage resources"}
	cmd.AddCommand(newDiskCommand(opts), newFileShareCommand(opts), newBackupScheduleCommand(opts))
	return cmd
}

func newDiskCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "disk",
		Aliases: []string{"disks"},
		Short:   "Manage disks",
		Example: examples(`
  metalhost disk list
  metalhost disk create --size-gib 100 --region datacenters/us-dal-1 --display-name data
  metalhost disk attach projects/p/disks/ID --vm virtual-machines/ID
  metalhost disk resize projects/p/disks/ID --size-gib 200`),
	}
	var pages pageFlags
	var project string
	list := &cobra.Command{Use: "list", Short: "List disks", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, project)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListDisks, &storagev1.ListDisksRequest{ProjectName: projectName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&project, "project", "", "project")
	cmd.AddCommand(list)

	cmd.AddCommand(&cobra.Command{Use: "get NAME", Short: "Get disk", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		resp, err := client.GetDisk(cmd.Context(), connect.NewRequest(&storagev1.GetDiskRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	var createProject, region, class, displayName, networkName, fromImageURL, fromSnapshot, diskID, requestKey string
	var size int32
	var labelPairs, annotationPairs []string
	create := &cobra.Command{Use: "create", Short: "Create a disk", RunE: func(cmd *cobra.Command, _ []string) error {
		if fromSnapshot != "" && diskID == "" {
			return fmt.Errorf("--id is required with --from-backup; reuse it when retrying the restore")
		}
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
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		key := retryKey(cmd, requestKey, "create")
		resp, err := client.CreateDisk(cmd.Context(), backupRequest(&storagev1.CreateDiskRequest{
			Parent: projectName,
			DiskId: diskID,
			Disk: &storagev1.Disk{
				DatacenterName: region,
				SizeGib:        size,
				StorageClass:   class,
				DisplayName:    displayName,
				NetworkName:    networkName,
				Labels:         stringMapFromPairs(labelPairs),
				Annotations:    stringMapFromPairs(annotationPairs),
			},
			FromImageUrl: fromImageURL,
			FromSnapshot: fromSnapshot,
		}, key))
		if err != nil {
			return unknownWithKey(err, "the disk was created", key)
		}
		return ctx.writeWhenReady(cmd, resp.Msg, diskReadiness(resp.Msg.GetDisk()), "the disk", "disk get",
			func(c context.Context, name string) (proto.Message, readiness, error) {
				resp, err := client.GetDisk(c, connect.NewRequest(&storagev1.GetDiskRequest{Name: name}))
				if err != nil {
					return nil, readiness{}, err
				}
				return resp.Msg, diskReadiness(resp.Msg.GetDisk()), nil
			})
	}}
	create.Flags().StringVar(&createProject, "project", "", "project")
	create.Flags().StringVar(&region, "region", "", "datacenter, e.g. datacenters/us-dal-1")
	create.Flags().Int32Var(&size, "size-gib", 0, "size GiB (1-1024)")
	create.Flags().StringVar(&class, "class", "nvme", "storage class (currently only 'nvme')")
	create.Flags().StringVar(&displayName, "display-name", "", "display name")
	create.Flags().StringVar(&networkName, "network", "", "network the disk is used in (default: the project's default network)")
	create.Flags().StringVar(&fromImageURL, "from-image-url", "", "address of a raw disk image to fill the disk with")
	create.Flags().StringVar(&fromSnapshot, "from-backup", "", "restore a single-disk backup into a new, separately billed disk")
	create.Flags().StringVar(&diskID, "id", "", "client-chosen disk ID; reuse it when retrying a restore")
	create.Flags().StringVar(&requestKey, "idempotency-key", "", "reuse this key for retries of the same request")
	create.MarkFlagsMutuallyExclusive("from-image-url", "from-backup")
	create.Flags().StringSliceVar(&labelPairs, "label", nil, "labels as key=value (repeatable)")
	create.Flags().StringSliceVar(&annotationPairs, "annotation", nil, "annotations as key=value (repeatable)")
	cmd.AddCommand(create)

	var diskDelYes bool
	diskDelete := &cobra.Command{Use: "delete NAME", Short: "Delete disk", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		if err := confirmDestructive(cmd, diskDelYes, "Delete disk", args[0]); err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		resp, err := client.DeleteDisk(cmd.Context(), connect.NewRequest(&storagev1.DeleteDiskRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return writeDeleted(cmd, ctx, "disk", args[0], resp.Msg)
	}}
	diskDelete.Flags().BoolVar(&diskDelYes, "yes", false, "skip the interactive confirmation prompt")
	cmd.AddCommand(diskDelete)

	var resizeSize int32
	var resizeYes bool
	resize := &cobra.Command{Use: "resize NAME", Short: "Make a disk larger", Long: `Make a disk larger. A disk cannot be made smaller. Enlarge the file system in the VM afterwards.

The boot disk of a VM that is paid for in advance is part of its term. The larger size is charged at
once, for the rest of the term. The amount is shown first.`, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		if resizeSize <= 0 {
			return refuse("nothing was changed: say the new size with --size-gib")
		}
		quote, err := client.QuoteDiskResize(cmd.Context(), connect.NewRequest(&storagev1.QuoteDiskResizeRequest{DiskName: args[0], NewSizeGib: resizeSize}))
		if err != nil {
			err = withoutPrice(cmd, resizeYes, err)
		} else {
			err = approveUpgrade(cmd, resizeYes, quote.Msg.GetDueNowMinor(), quote.Msg.GetCurrency(), quote.Msg.GetTermEndUnix(), "")
		}
		if err != nil {
			return err
		}
		resp, err := client.ResizeDisk(cmd.Context(), connect.NewRequest(&storagev1.ResizeDiskRequest{DiskName: args[0], NewSizeGib: resizeSize}))
		if err != nil {
			return unknownOr(err, "the disk was resized", "metalhost disk get "+args[0])
		}
		return ctx.write(resp.Msg)
	}}
	resize.Flags().Int32Var(&resizeSize, "size-gib", 0, "new size in GiB (must be > current size)")
	resize.Flags().BoolVar(&resizeYes, "yes", false, "pay for the larger size without asking")
	cmd.AddCommand(resize)

	var attachVM string
	attach := &cobra.Command{Use: "attach NAME", Short: "Attach a disk to a VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		resp, err := client.AttachDisk(cmd.Context(), connect.NewRequest(&storagev1.AttachDiskRequest{DiskName: args[0], VmName: attachVM}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	attach.Flags().StringVar(&attachVM, "vm", "", "target VM resource name (required)")
	cmd.AddCommand(attach)

	cmd.AddCommand(&cobra.Command{Use: "detach NAME", Short: "Detach a disk from its VM", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		resp, err := client.DetachDisk(cmd.Context(), connect.NewRequest(&storagev1.DetachDiskRequest{DiskName: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	var updateDisplay string
	var clearLabels, clearAnnotations bool
	update := &cobra.Command{Use: "update NAME", Short: "Update a disk's display name / labels / annotations", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		// Resource-oriented update: the field mask names which mutable fields to write, and the
		// value comes off the embedded disk. clear-labels/clear-annotations map to naming the
		// field in the mask with an empty map (replace-not-merge semantics).
		// An update that names no field would clear all of them.
		disk := &storagev1.Disk{Name: args[0]}
		var paths []string
		if cmd.Flags().Changed("display-name") {
			disk.DisplayName = updateDisplay
			paths = append(paths, "display_name")
		}
		if clearLabels {
			paths = append(paths, "labels")
		}
		if clearAnnotations {
			paths = append(paths, "annotations")
		}
		if len(paths) == 0 {
			return refuse("nothing was changed: say what to change, with --display-name, --clear-labels or --clear-annotations")
		}
		req := &storagev1.UpdateDiskRequest{Disk: disk, UpdateMask: &fieldmaskpb.FieldMask{Paths: paths}}
		resp, err := client.UpdateDisk(cmd.Context(), connect.NewRequest(req))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	update.Flags().StringVar(&updateDisplay, "display-name", "", "new display name")
	update.Flags().BoolVar(&clearLabels, "clear-labels", false, "clear all labels")
	update.Flags().BoolVar(&clearAnnotations, "clear-annotations", false, "clear all annotations")
	cmd.AddCommand(update)

	cmd.AddCommand(newDiskBackupCommand(opts))
	attachNameCompleter(cmd, diskNameCompleter(opts))
	return cmd
}

func newFileShareCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "file-share", Aliases: []string{"file-shares"}, Short: "Manage file shares (NFS)"}
	var pages pageFlags
	var project string
	list := &cobra.Command{Use: "list", Short: "List file shares", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, project)
		if err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListFileShares, &storagev1.ListFileSharesRequest{ProjectName: projectName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&project, "project", "", "project")
	cmd.AddCommand(list)

	var createProject, createDC, createClass, createDisplay string
	var createSize int32
	var fsLabelPairs, fsAnnotationPairs []string
	create := &cobra.Command{Use: "create", Short: "Create a file share", Long: `Create a file share that the VMs of a project can mount over NFS.

A file share is offered only where the project has a single network in the datacenter and that
network is not a VPC. Anywhere else the request is refused.`, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, createProject)
		if err != nil {
			return err
		}
		if createDC == "" {
			createDC = ctx.profile.Region
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		resp, err := client.CreateFileShare(cmd.Context(), connect.NewRequest(&storagev1.CreateFileShareRequest{
			ProjectName:    projectName,
			DatacenterName: createDC,
			SizeGib:        createSize,
			StorageClass:   createClass,
			DisplayName:    createDisplay,
			Labels:         stringMapFromPairs(fsLabelPairs),
			Annotations:    stringMapFromPairs(fsAnnotationPairs),
		}))
		if err != nil {
			return unknownOr(err, "the file share was created", "metalhost file-share list")
		}
		if resp.Msg.GetOperationName() != "" {
			return ctx.write(resp.Msg)
		}
		return ctx.writeWhenReady(cmd, resp.Msg, fileShareReadiness(resp.Msg.GetFileShare()), "the file share", "file-share get --name",
			func(c context.Context, name string) (proto.Message, readiness, error) {
				resp, err := client.GetFileShare(c, connect.NewRequest(&storagev1.GetFileShareRequest{Name: name}))
				if err != nil {
					return nil, readiness{}, err
				}
				return resp.Msg, fileShareReadiness(resp.Msg.GetFileShare()), nil
			})
	}}
	create.Flags().StringVar(&createProject, "project", "", "project (defaults to active project)")
	create.Flags().StringVar(&createDC, "datacenter", "", "datacenter (defaults to profile region)")
	create.Flags().Int32Var(&createSize, "size-gib", 0, "size GiB (required)")
	create.Flags().StringVar(&createClass, "class", "cephfs-rwx", "storage tier alias")
	create.Flags().StringVar(&createDisplay, "display-name", "", "display name")
	create.Flags().StringSliceVar(&fsLabelPairs, "label", nil, "labels as key=value (repeatable)")
	create.Flags().StringSliceVar(&fsAnnotationPairs, "annotation", nil, "annotations as key=value (repeatable)")
	cmd.AddCommand(create)

	var fsDelYes bool
	fsDelete := &cobra.Command{Use: "delete NAME", Short: "Delete a file share", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		if err := confirmDestructive(cmd, fsDelYes, "Delete file share", args[0]); err != nil {
			return err
		}
		client, err := ctx.storageClient()
		if err != nil {
			return err
		}
		resp, err := client.DeleteFileShare(cmd.Context(), connect.NewRequest(&storagev1.DeleteFileShareRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return writeDeleted(cmd, ctx, "file-share", args[0], resp.Msg)
	}}
	fsDelete.Flags().BoolVar(&fsDelYes, "yes", false, "skip the interactive confirmation prompt")
	cmd.AddCommand(fsDelete)

	attachNameCompleter(cmd, fileShareNameCompleter(opts))
	return cmd
}

func diskReadiness(d *storagev1.Disk) readiness {
	return readiness{name: d.GetName(), state: d.GetState(), reason: d.GetStateMessage()}
}

func fileShareReadiness(s *storagev1.FileShare) readiness {
	return readiness{name: s.GetName(), state: s.GetState()}
}
