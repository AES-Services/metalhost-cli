package command

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	catalogv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1/computev1connect"
	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"
	storagev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/storage/v1"

	"github.com/AES-Services/metalhost-cli/internal/output"
)

// termPrice is the price of one term that is paid in advance, before tax, and the length of the term
// in words.
func termPrice(quote *catalogv1.QuoteVirtualMachineResponse, mode computev1.BillingMode) (price, term string, err error) {
	var minor int64
	switch mode {
	case computev1.BillingMode_BILLING_MODE_MONTHLY_1:
		minor, term = quote.GetMonthly_1Minor(), "1 month"
	case computev1.BillingMode_BILLING_MODE_MONTHLY_3:
		minor, term = quote.GetMonthly_3Minor(), "3 months"
	case computev1.BillingMode_BILLING_MODE_MONTHLY_6:
		minor, term = quote.GetMonthly_6Minor(), "6 months"
	case computev1.BillingMode_BILLING_MODE_MONTHLY_12:
		minor, term = quote.GetMonthly_12Minor(), "12 months"
	}
	if minor <= 0 {
		return "", "", errors.New("there is no price for this billing mode")
	}
	return output.Money(minor, quote.GetCurrency()), term, nil
}

// approveTerm says what a term that is paid in advance costs and asks. shape is the VM as it is
// priced; notice puts the price and the length of the term into words.
func approveTerm(cmd *cobra.Command, cc *commandContext, yes bool, mode computev1.BillingMode, shape func() (*catalogv1.QuoteVirtualMachineRequest, error), notice func(price, term string) string, question string) error {
	price, term, err := func() (string, string, error) {
		request, err := shape()
		if err != nil {
			return "", "", err
		}
		client, err := cc.catalogClient()
		if err != nil {
			return "", "", err
		}
		quote, err := client.QuoteVirtualMachine(cmd.Context(), connect.NewRequest(request))
		if err != nil {
			return "", "", err
		}
		return termPrice(quote.Msg, mode)
	}()
	if err != nil {
		return withoutPrice(cmd, yes, err)
	}
	return askAtTerminal(cmd, yes, notice(price, term), question)
}

// withoutPrice decides what happens when the price of a change could not be read. A person is not
// asked to pay an amount nobody can name; a script goes on, as it did before prices were shown.
func withoutPrice(cmd *cobra.Command, yes bool, err error) error {
	if yes || !stdinIsTerminal(cmd) {
		fmt.Fprintf(cmd.ErrOrStderr(), "The price could not be read: %s\n", errorText(err))
		return nil
	}
	return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
		"nothing was changed, because the price could not be read: %s\nTo go on without seeing it, add --yes.", errorText(err))}
}

// manifestShape is what the first term of a new VM is priced on. A reserved public IP is not part of
// it: it has its own price.
func manifestShape(ctx context.Context, cc *commandContext, spec *computev1.VirtualMachineSpec) (*catalogv1.QuoteVirtualMachineRequest, error) {
	shape := &catalogv1.QuoteVirtualMachineRequest{
		Vcpus: spec.GetCompute().GetVcpus(), RamGib: spec.GetCompute().GetRamGib(), CpuClass: spec.GetCompute().GetCpuClass(),
		GpuModel: spec.GetCompute().GetGpu().GetModel(), GpuCount: spec.GetCompute().GetGpu().GetCount(),
		BootDiskGib: spec.GetBoot().GetDiskGib(),
	}
	if spec.GetNetwork().GetPublicIpv4() {
		shape.PublicIpv4Count = 1
	}
	if name := spec.GetBoot().GetDiskName(); name != "" {
		size, err := diskSizeGib(ctx, cc, name)
		if err != nil {
			return nil, err
		}
		shape.BootDiskGib = size
	}
	return shape, nil
}

// renewalShape is what the next term of a VM is priced on: the VM as it is now, its boot disk and
// every public IPv4 address it uses.
func renewalShape(ctx context.Context, cc *commandContext, vm *computev1.VirtualMachine) (*catalogv1.QuoteVirtualMachineRequest, error) {
	shape := &catalogv1.QuoteVirtualMachineRequest{
		Vcpus: vm.GetVcpus(), RamGib: vm.GetRamGib(), CpuClass: vm.GetCpuClass(), GpuModel: vm.GetGpuModel(), GpuCount: vm.GetGpuCount(),
	}
	if name := vm.GetBootDisk(); name != "" {
		size, err := diskSizeGib(ctx, cc, name)
		if err != nil {
			return nil, err
		}
		shape.BootDiskGib = size
	}
	client, err := cc.networkClient()
	if err != nil {
		return nil, err
	}
	for token := ""; ; {
		page, err := client.ListPublicIps(ctx, connect.NewRequest(&networkv1.ListPublicIpsRequest{ProjectName: vm.GetProjectName(), PageSize: 100, PageToken: token}))
		if err != nil {
			return nil, err
		}
		for _, ip := range page.Msg.GetPublicIps() {
			if ip.GetTargetVm() == vm.GetName() && ip.GetState() == "ACTIVE" {
				shape.PublicIpv4Count++
			}
		}
		if token = page.Msg.GetNextPageToken(); token == "" {
			return shape, nil
		}
	}
}

// restoreShape is what the first term of a VM made from a backup is priced on. The backup does not
// say which size its VM had, so the price needs the size from the flags.
func restoreShape(ctx context.Context, client computev1connect.ComputeServiceClient, req *computev1.CreateVirtualMachineFromBackupRequest) (*catalogv1.QuoteVirtualMachineRequest, error) {
	if req.GetVcpus() <= 0 || req.GetRamGib() <= 0 || req.GetCpuClass() == "" {
		return nil, refuse("give the size of the new VM with --vcpus, --ram-gib and --cpu-class to see it")
	}
	resp, err := client.GetVmSnapshot(ctx, connect.NewRequest(&computev1.GetVmSnapshotRequest{Name: req.GetVmSnapshotName()}))
	if err != nil {
		return nil, err
	}
	backup := resp.Msg.GetSnapshot()
	shape := &catalogv1.QuoteVirtualMachineRequest{
		Vcpus: req.GetVcpus(), RamGib: req.GetRamGib(), CpuClass: req.GetCpuClass(), GpuModel: backup.GetGpuModel(), GpuCount: backup.GetGpuCount(),
	}
	for _, volume := range backup.GetVolumes() {
		if volume.GetRole() == "BOOT" {
			shape.BootDiskGib = volume.GetSizeGib()
		}
	}
	if req.GetAssignPublicIpv4() && !backup.GetPrivateOnly() {
		shape.PublicIpv4Count = 1
	}
	return shape, nil
}

func diskSizeGib(ctx context.Context, cc *commandContext, name string) (int32, error) {
	client, err := cc.storageClient()
	if err != nil {
		return 0, err
	}
	resp, err := client.GetDisk(ctx, connect.NewRequest(&storagev1.GetDiskRequest{Name: name}))
	if err != nil {
		return 0, err
	}
	return resp.Msg.GetDisk().GetSizeGib(), nil
}

// approveUpgrade asks before a resize that is charged at once, because the VM is paid for in advance.
// due is what the rest of the term costs more. A resize that costs nothing now is not asked about.
func approveUpgrade(cmd *cobra.Command, yes bool, due int64, currency string, termEnd int64, notice string) error {
	if due <= 0 {
		if notice != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), notice)
		}
		return nil
	}
	price := output.Money(due, currency)
	text := fmt.Sprintf("The VM is paid for in advance. The larger size costs %s for the rest of the term, until %s, charged now.", price, utcDate(termEnd))
	if notice != "" {
		text += "\n" + notice
	}
	return askAtTerminal(cmd, yes, text, fmt.Sprintf("Pay %s and resize?", price))
}

func utcDate(unix int64) string { return time.Unix(unix, 0).UTC().Format(time.DateOnly) }

func utcTime(unix int64) string { return time.Unix(unix, 0).UTC().Format("2006-01-02 15:04:05") }

// spendText is an amount the API states as a decimal number of cents.
func spendText(minorDecimal, currency string) string {
	amount, ok := new(big.Float).SetString(minorDecimal)
	if !ok {
		return "-"
	}
	minor, _ := amount.Int64()
	return output.Money(minor, currency)
}
