package command

import (
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/compute/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/compute/v1/computev1connect"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/ops/v1"
)

// paidInAdvance reports a billing mode whose first term is paid when the VM is created. The server
// tells such a purchase from its repeat by the idempotency key alone, and refuses one without a key.
func paidInAdvance(mode computev1.BillingMode) bool {
	return mode != computev1.BillingMode_BILLING_MODE_UNSPECIFIED && mode != computev1.BillingMode_BILLING_MODE_HOURLY
}

// newVMKey makes a key for one create and says it before the request leaves: a process killed while
// it waits says nothing more.
func newVMKey(cmd *cobra.Command) string {
	key := newRequestID()
	fmt.Fprintf(cmd.ErrOrStderr(), "Idempotency key %s (pass --idempotency-key %s to retry this create).\n", key, key)
	return key
}

// applyKey is the idempotency key of `vm apply`. The key of a VM that is paid for in advance comes
// from its name: names are not unique, so with a random key, applying the manifest again would buy a
// second VM. The server keeps the keys of two projects apart. Other creates go without a key, as
// before, except one that takes a reserved public IP: the server demands a key for it, and the
// address cannot be taken twice.
func applyKey(cmd *cobra.Command, manifest *computev1.VirtualMachineManifest, given string) (string, error) {
	if given != "" {
		return given, nil
	}
	if paidInAdvance(manifest.GetSpec().GetBilling().GetMode()) {
		name := strings.TrimSpace(manifest.GetMetadata().GetName())
		if name == "" {
			return "", refuse("nothing was sent: this VM is paid for in advance, and without a name nothing keeps a second run from buying another one. Set metadata.name, or pass --idempotency-key with a key of your own")
		}
		key := "vm-apply/" + name
		fmt.Fprintf(cmd.ErrOrStderr(), "Idempotency key %s, from metadata.name. If you do not see the result below, run the same command again: it will not buy a second VM.\n", key)
		return key, nil
	}
	if manifest.GetSpec().GetNetwork().GetPublicIpName() != "" {
		return newVMKey(cmd), nil
	}
	return "", nil
}

// createVM sends a create once and prints the answer. With a key, the answer can be the create that
// an earlier run started.
func createVM(cmd *cobra.Command, cc *commandContext, manifest *computev1.VirtualMachineManifest, key string) error {
	client, err := cc.computeClient()
	if err != nil {
		return err
	}
	resp, err := client.CreateVirtualMachine(cmd.Context(), backupRequest(&computev1.CreateVirtualMachineRequest{Manifest: manifest}, key))
	if err != nil {
		return vmCreateFailure(err, key)
	}
	if err := cc.write(resp.Msg); err != nil || key == "" {
		return err
	}
	return earlierVMCreate(cmd, client, resp.Msg.GetOperation(), key)
}

func vmCreateFailure(err error, key string) error {
	switch {
	case key != "" && connect.CodeOf(err) == connect.CodeAborted:
		return &exitError{code: exitCodeFor(connect.CodeAborted), cause: err, message: fmt.Sprintf(
			"nothing new was created: %s (key %s).\nThis command creates a VM and cannot change one. To create another VM, use another --idempotency-key.", errorText(err), key)}
	case key != "" && outcomeUnknown(err):
		return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf(
			"we do not know whether the VM was created (%s).\nRun the same command again with --idempotency-key %s; it will not create a second VM.", errorText(err), key)}
	}
	return unknownOr(err, "the VM was created", "metalhost vm list")
}

// earlierVMCreate says that a key was answered with a create that has already ended, which a new
// one never has. The server answers so for good, also when that create failed or its VM is deleted.
func earlierVMCreate(cmd *cobra.Command, client computev1connect.ComputeServiceClient, op *opsv1.Operation, key string) error {
	const another = "To create another VM, use another --idempotency-key."
	switch op.GetState() {
	case opsv1.State_STATE_FAILED, opsv1.State_STATE_CANCELLED:
		return refuse("nothing new was created: the create with the idempotency key %s ended earlier, in state %s.\n%s",
			key, strings.TrimPrefix(op.GetState().String(), "STATE_"), another)
	case opsv1.State_STATE_SUCCEEDED:
	default:
		return nil
	}
	vm := op.GetMetadata()["virtual_machine_name"]
	if vm != "" {
		_, err := client.GetVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.GetVirtualMachineRequest{Name: vm}))
		if err != nil && connect.CodeOf(err) == connect.CodeNotFound {
			return refuse("nothing new was created: the VM created earlier with the idempotency key %s, %s, no longer exists.\n%s", key, vm, another)
		}
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Nothing new was created or paid for: this is the create of an earlier run with the idempotency key %s.\n%s\n", key, another)
	return nil
}
