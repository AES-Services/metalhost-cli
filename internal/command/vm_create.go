package command

import (
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	catalogv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1/computev1connect"
	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/ops/v1"
)

// paidInAdvance reports a billing mode whose first term is paid when the VM is created. The server
// tells such a purchase from its repeat by the idempotency key alone, and refuses one without a key.
func paidInAdvance(mode computev1.BillingMode) bool {
	return mode != computev1.BillingMode_BILLING_MODE_UNSPECIFIED && mode != computev1.BillingMode_BILLING_MODE_HOURLY
}

const purchaseQuestion = "Buy it?"

func purchaseNotice(autorenew bool) func(price, term string) string {
	return func(price, term string) string {
		text := fmt.Sprintf("This VM is paid for in advance: %s before tax for %s, charged now.", price, term)
		if autorenew {
			text += " It renews by itself: another " + term + " is charged when the term ends."
		}
		return text
	}
}

// approvePurchase shows what a VM that is paid for in advance costs, and asks. A VM billed by the
// hour is not asked about: it can be deleted at any time.
func approvePurchase(cmd *cobra.Command, cc *commandContext, yes bool, manifest *computev1.VirtualMachineManifest) error {
	billing := manifest.GetSpec().GetBilling()
	if !paidInAdvance(billing.GetMode()) {
		return nil
	}
	shape := func() (*catalogv1.QuoteVirtualMachineRequest, error) {
		return manifestShape(cmd.Context(), cc, manifest.GetSpec())
	}
	return approveTerm(cmd, cc, yes, billing.GetMode(), shape, purchaseNotice(billing.GetAutorenew()), purchaseQuestion)
}

// errNoBootSource refuses a VM that would start without a system of its own.
func errNoBootSource(options string) error {
	return refuse("nothing was sent: say what the VM starts from, with %s", options)
}

// createVMKey is the idempotency key of one create. Every create has one: without it, a repeat after
// a lost answer makes a second VM. It is said beforehand when the repeat would cost most or cannot
// work: a VM paid for in advance and one that takes a reserved address. For any other VM it is said
// only when the answer is lost.
func createVMKey(cmd *cobra.Command, manifest *computev1.VirtualMachineManifest, given string) string {
	if paidInAdvance(manifest.GetSpec().GetBilling().GetMode()) || manifest.GetSpec().GetNetwork().GetPublicIpName() != "" {
		return retryKey(cmd, given, "create")
	}
	return defaultString(given, newRequestID())
}

// applyKey is the idempotency key of `vm apply`. The key of a VM that is paid for in advance comes
// from its name: names are not unique, so with a random key, applying the manifest again would buy a
// second VM. The server keeps the keys of two projects apart. Every other run creates a VM of its own.
func applyKey(cmd *cobra.Command, manifest *computev1.VirtualMachineManifest, given string) (string, error) {
	if given != "" || !paidInAdvance(manifest.GetSpec().GetBilling().GetMode()) {
		return createVMKey(cmd, manifest, given), nil
	}
	name := strings.TrimSpace(manifest.GetMetadata().GetName())
	if name == "" {
		return "", refuse("nothing was sent: this VM is paid for in advance, and without a name nothing keeps a second run from buying another one. Set metadata.name, or pass --idempotency-key with a key of your own")
	}
	key := "vm-apply/" + name
	fmt.Fprintf(cmd.ErrOrStderr(), "Idempotency key %s, from metadata.name. If you do not see the result below, run the same command again: it will not buy a second VM.\n", key)
	return key, nil
}

// publicIPGenerationNow is the generation that a reserved address has. The create is refused when it
// changes in between. A retry has to state the same one, so it is said.
func publicIPGenerationNow(cmd *cobra.Command, cc *commandContext, name string) (int64, error) {
	client, err := cc.networkClient()
	if err != nil {
		return 0, err
	}
	resp, err := client.GetPublicIp(cmd.Context(), connect.NewRequest(&networkv1.GetPublicIpRequest{Name: name}))
	if err != nil {
		return 0, err
	}
	generation := resp.Msg.GetPublicIp().GetGeneration()
	if generation < 1 {
		return 0, refuse("nothing was sent: this address is not reserved, and only a reserved one can move to a new VM (`metalhost public-ip list` shows which are)")
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Address generation %d (pass --public-ip-generation %d to retry this create).\n", generation, generation)
	return generation, nil
}

// createVM sends a create once and prints the answer.
func createVM(cmd *cobra.Command, cc *commandContext, manifest *computev1.VirtualMachineManifest, key string) error {
	client, err := cc.computeClient()
	if err != nil {
		return err
	}
	resp, err := client.CreateVirtualMachine(cmd.Context(), backupRequest(&computev1.CreateVirtualMachineRequest{Manifest: manifest}, key))
	if err != nil {
		return reservedAddressRetry(cmd, manifest, vmCreateFailure(err, key))
	}
	return writeCreatedVM(cmd, cc, client, resp.Msg, resp.Msg.GetOperation(), key)
}

// writeCreatedVM prints the answer to a create, which can be the create that an earlier run with the
// same key started.
func writeCreatedVM(cmd *cobra.Command, cc *commandContext, client computev1connect.ComputeServiceClient, answer proto.Message, op *opsv1.Operation, key string) error {
	if err := cc.write(answer); err != nil {
		return err
	}
	return earlierVMCreate(cmd, client, op, key)
}

func vmCreateFailure(err error, key string) error {
	switch {
	case connect.CodeOf(err) == connect.CodeAborted:
		return &exitError{code: exitCodeFor(connect.CodeAborted), cause: err, message: fmt.Sprintf(
			"nothing new was created: %s (key %s).\nThis command creates a VM and cannot change one. To create another VM, use another --idempotency-key.", errorText(err), key)}
	case outcomeUnknown(err):
		return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf(
			"we do not know whether the VM was created (%s).\nRun the same command again with --idempotency-key %s; it will not create a second VM.", errorText(err), key)}
	}
	return err
}

// reservedAddressRetry adds the generation to what a failed create says about a retry, when the
// command read it. The create that took the address has changed it, so the same command typed again
// states another one, which the server refuses as another VM.
func reservedAddressRetry(cmd *cobra.Command, manifest *computev1.VirtualMachineManifest, err error) error {
	flag := cmd.Flags().Lookup("public-ip-generation")
	generation := manifest.GetSpec().GetNetwork().GetExpectedPublicIpGeneration()
	var failure *exitError
	if flag == nil || flag.Changed || generation == 0 || !errors.As(err, &failure) {
		return err
	}
	if failure.code == exitUnavailable {
		failure.message += fmt.Sprintf("\nAdd --public-ip-generation %d as well: the address has another generation once the VM has it.", generation)
	} else {
		failure.message = "nothing new was created: this idempotency key belongs to an earlier create, and this command differs from it.\n" +
			"To repeat that create, add the --public-ip-generation that it printed: the address has another generation since. `metalhost vm list` shows whether the VM exists.\n" +
			"To create another VM, use another --idempotency-key."
	}
	return failure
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
