package command

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"gopkg.in/yaml.v3"

	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
)

// vmApplyCommand implements `metalhost vm apply -f vm.yaml` — create a VM from a declarative
// VirtualMachineManifest file (the same schema the dashboard sends). The manifest is the public
// contract; this is just yaml/json → the proto message → CreateVirtualMachine.
func vmApplyCommand(opts *rootOptions) *cobra.Command {
	var file, project, region, key string
	var yes bool
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Create a VM from a declarative manifest file (-f vm.yaml)",
		Long: "Create a VM from a VirtualMachineManifest (compute.metalhost.io/v1) in YAML or JSON.\n" +
			"The file holds one VM. --project and --region fill metadata.project and spec.region when the file leaves\n" +
			"them out; after them comes the active profile. A flag that says something else than the file is refused.\n\n" +
			"Each run creates another VM, unless the VM is paid for in advance (a monthly spec.billing.mode).\n" +
			"Such a VM is bought once for each metadata.name in a project: applying the manifest again shows\n" +
			"the first create. To buy another VM with the same name, pass a new --idempotency-key.\n" +
			"The price of the whole term is shown before it is charged.\n\n" +
			"To install a VM from an ISO, give spec.boot.install_iso the object key that `metalhost baremetal iso list`\n" +
			"shows, and spec.boot.disk_gib. See `metalhost vm create --help`.\n\n" +
			"Example:\n  metalhost vm apply -f vm.yaml",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(file) == "" {
				return refuse("-f/--file is required")
			}
			data, err := readManifestInput(file)
			if err != nil {
				return err
			}
			manifest, err := parseVMManifest(data)
			if err != nil {
				return err
			}
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			if manifest.Metadata == nil {
				manifest.Metadata = &computev1.VirtualMachineMetadata{}
			}
			if manifest.Spec == nil {
				manifest.Spec = &computev1.VirtualMachineSpec{}
			}
			if manifest.Metadata.Project, err = manifestScope("--project", "metadata.project", project, manifest.Metadata.GetProject(), ctx.profile.Project); err != nil {
				return err
			}
			if manifest.Spec.Region, err = manifestScope("--region", "spec.region", region, manifest.Spec.GetRegion(), ctx.profile.Region); err != nil {
				return err
			}
			if boot := manifest.Spec.GetBoot(); cmp.Or(boot.GetImage(), boot.GetImageUrl(), boot.GetDiskName(), boot.GetInstallIso()) == "" {
				return errNoBootSource("spec.boot in the manifest, for example boot: {image: ubuntu-24-04, disk_gib: 40}")
			}
			key, err := applyKey(cmd, manifest, strings.TrimSpace(key))
			if err != nil {
				return err
			}
			prepareISOInstall(cmd, ctx, manifest.GetSpec())
			if err := approvePurchase(cmd, ctx, yes, manifest); err != nil {
				return err
			}
			return createVM(cmd, ctx, manifest, key)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "manifest file (YAML or JSON; '-' for stdin)")
	cmd.Flags().StringVar(&project, "project", "", "project of the VM, when the manifest does not say it")
	cmd.Flags().StringVar(&region, "region", "", "datacenter of the VM, when the manifest does not say it")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "key of this create: a run with a key used before creates nothing new (default for a VM paid for in advance: from metadata.name)")
	cmd.Flags().BoolVar(&yes, "yes", false, "pay for a monthly VM without asking")
	return cmd
}

// manifestScope is where the VM is created: what the manifest says, else the flag, else the profile.
// A flag that differs from the manifest is refused: either could be the mistake, and the VM would be
// made and billed in the wrong place.
func manifestScope(flag, field, given, inManifest, inProfile string) (string, error) {
	given, inManifest = strings.TrimSpace(given), strings.TrimSpace(inManifest)
	if given != "" && inManifest != "" && given != inManifest {
		return "", refuse("nothing was sent: %s says %s, but %s in the manifest says %s. Change one of them", flag, given, field, inManifest)
	}
	return cmp.Or(inManifest, given, strings.TrimSpace(inProfile)), nil
}

// readManifestInput reads the manifest from a path, or stdin when path is "-".
func readManifestInput(path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(os.Stdin)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest %q: %w", path, err)
	}
	return data, nil
}

// parseVMManifest decodes a YAML or JSON VirtualMachineManifest. YAML is converted to JSON and fed
// to protojson so proto field semantics (enum names, camelCase json names) apply uniformly.
func parseVMManifest(data []byte) (*computev1.VirtualMachineManifest, error) {
	raw, err := onlyDocument(data)
	if err != nil {
		return nil, err
	}
	j, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	var m computev1.VirtualMachineManifest
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(j, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	return &m, nil
}

// onlyDocument reads the one YAML document of a file. A second one would be left out without a word,
// and its VM never created.
func onlyDocument(data []byte) (any, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var first any
	for {
		var document any
		if err := decoder.Decode(&document); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("parse manifest: %w", err)
		}
		switch {
		case document == nil:
		case first != nil:
			return nil, refuse("nothing was sent: the file holds more than one document. Give each VM a file of its own")
		default:
			first = document
		}
	}
	if first == nil {
		return nil, refuse("nothing was sent: the manifest is empty")
	}
	return first, nil
}
