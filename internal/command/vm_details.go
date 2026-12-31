package command

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	catalogv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1/computev1connect"
	storagev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/storage/v1"
)

func vmImageCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "image", Aliases: []string{"images"}, Short: "Show the operating system images"}
	cmd.AddCommand(&cobra.Command{Use: "list", Short: "List the images that `vm create --image` takes", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cc, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := cc.catalogClient()
		if err != nil {
			return err
		}
		resp, err := client.ListImages(cmd.Context(), connect.NewRequest(&catalogv1.ListImagesRequest{}))
		if err != nil {
			return err
		}
		var rows [][]string
		for _, image := range resp.Msg.GetImages() {
			rows = append(rows, []string{image.GetId(), image.GetLabel(), image.GetDefaultUser()})
		}
		return cc.writeRows(resp.Msg, []string{"ID", "NAME", "LOGIN_USER"}, rows)
	}})
	return cmd
}

func listDeletedVMs(cmd *cobra.Command, cc *commandContext, client computev1connect.ComputeServiceClient, req *computev1.ListDeletedVirtualMachinesRequest, all bool) error {
	page, err := invokeList(cmd, client.ListDeletedVirtualMachines, req, all)
	if err != nil {
		return err
	}
	var rows [][]string
	for _, vm := range page.(*computev1.ListDeletedVirtualMachinesResponse).GetVirtualMachines() {
		var addresses []string
		for _, a := range vm.GetAddresses() {
			addresses = append(addresses, a.GetAddress())
		}
		spend := spendText(vm.GetSpendMinorDecimal(), vm.GetCurrency())
		if vm.GetSpendPending() {
			spend += " so far"
		}
		rows = append(rows, []string{vm.GetHostname(), lastSegment(vm.GetName()), strconv.Itoa(int(vm.GetVcpus())), strconv.Itoa(int(vm.GetRamGib())),
			defaultString(strings.Join(addresses, ", "), "-"), utcTime(vm.GetCreateTimeUnix()), utcTime(vm.GetDeleteTimeUnix()), spend})
	}
	return cc.writeRows(page, []string{"HOSTNAME", "NAME", "VCPUS", "RAM(GiB)", "PUBLIC_ADDRESSES", "CREATED(UTC)", "DELETED(UTC)", "COST"}, rows)
}

// disksOfDeletedVM says what a delete does to the disks of a VM.
func disksOfDeletedVM(cmd *cobra.Command, cc *commandContext, vm *computev1.VirtualMachine, deleteDisks bool) string {
	disks, err := attachedDisks(cmd, cc, vm)
	switch {
	case err != nil && deleteDisks:
		return fmt.Sprintf("Every disk of the VM is deleted with it, and everything on them is lost. They could not be listed: %s", errorText(err))
	case err != nil:
		return fmt.Sprintf("The disks of the VM are kept, and they are still billed. They could not be listed: %s", errorText(err))
	case len(disks) == 0:
		return "The VM has no disks."
	case deleteDisks:
		return "These disks are deleted with the VM, and everything on them is lost:\n" + bullets(disks)
	default:
		return "These disks are kept, and they are still billed:\n" + bullets(disks) + "\nTo delete them with the VM, add --delete-disks."
	}
}

func attachedDisks(cmd *cobra.Command, cc *commandContext, vm *computev1.VirtualMachine) ([]string, error) {
	client, err := cc.storageClient()
	if err != nil {
		return nil, err
	}
	page, err := invokeList(cmd, client.ListDisks, &storagev1.ListDisksRequest{ProjectName: vm.GetProjectName(), PageSize: 100}, true)
	if err != nil {
		return nil, err
	}
	var disks []string
	for _, d := range page.(*storagev1.ListDisksResponse).GetDisks() {
		if d.GetAttachedVm() != vm.GetName() {
			continue
		}
		text := fmt.Sprintf("%s, %d GiB (%s)", defaultString(d.GetDisplayName(), "no display name"), d.GetSizeGib(), d.GetName())
		if d.GetName() == vm.GetBootDisk() {
			text += ", boot disk"
		}
		disks = append(disks, text)
	}
	return disks, nil
}

// restartNotice says that a resize interrupts the VM, when it is running.
func restartNotice(cmd *cobra.Command, client computev1connect.ComputeServiceClient, name string) string {
	resp, err := client.GetVirtualMachine(cmd.Context(), connect.NewRequest(&computev1.GetVirtualMachineRequest{Name: name}))
	if err != nil || resp.Msg.GetVirtualMachine().GetState() != "RUNNING" {
		return ""
	}
	return "The VM is running: it is stopped, resized and started again."
}

func vmBackupReadiness(s *computev1.VmSnapshot) readiness {
	return readiness{name: s.GetName(), state: s.GetState(), reason: s.GetErrorMessage()}
}

// metricRows sums up each metric in one line: a table of every sample is too long to read.
func metricRows(resp *computev1.GetVMMetricsResponse) [][]string {
	units := map[string]string{
		"cpu_utilization_pct": "percent", "memory_used_bytes": "GiB",
		"disk_read_bps": "MB/s", "disk_write_bps": "MB/s", "net_rx_bps": "MB/s", "net_tx_bps": "MB/s",
	}
	scale := map[string]float64{"GiB": 1 << 30, "MB/s": 1e6}
	var rows [][]string
	for _, series := range resp.GetSeries() {
		unit := units[series.GetMetric()]
		rows = append(rows, append([]string{series.GetMetric(), defaultString(unit, "-")}, sampleCells(series.GetSamples(), scale[unit])...))
	}
	return rows
}

// sampleCells are the latest, lowest, average and highest value of a series, the number of its
// samples and the time of the last one. by is what a value is divided by, for its unit.
func sampleCells[S interface {
	GetValue() float64
	GetTimestampUnix() int64
}](samples []S, by float64) []string {
	if len(samples) == 0 {
		return []string{"-", "-", "-", "-", "0", "-"}
	}
	show := func(v float64) string {
		if by != 0 {
			v /= by
		}
		return strconv.FormatFloat(v, 'f', 2, 64)
	}
	low, high, sum := samples[0].GetValue(), samples[0].GetValue(), 0.0
	for _, s := range samples {
		low, high, sum = min(low, s.GetValue()), max(high, s.GetValue()), sum+s.GetValue()
	}
	last := samples[len(samples)-1]
	return []string{show(last.GetValue()), show(low), show(sum / float64(len(samples))), show(high), strconv.Itoa(len(samples)), utcTime(last.GetTimestampUnix())}
}

// consoleAddress is the whole address of a console: the API gives the path, and it is on the API's host.
func consoleAddress(endpoint, path string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return path
	}
	scheme := "wss"
	if u.Scheme == "http" {
		scheme = "ws"
	}
	return scheme + "://" + u.Host + path
}

// passwordFrom reads a password given on standard input: the first line, without its line end.
func passwordFrom(in io.Reader) (string, error) {
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password from standard input: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", refuse("nothing was sent: --password-stdin found no password on standard input")
	}
	return password, nil
}
