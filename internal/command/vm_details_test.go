package command

import (
	"strings"
	"testing"
)

func TestDeleteSaysWhatHappensToTheDisks(t *testing.T) {
	const disks = `{"disks":[{"name":"projects/p/disks/1","displayName":"system","sizeGib":40,"attachedVm":"virtual-machines/1"},{"name":"projects/p/disks/2","displayName":"other","sizeGib":10}],"nextPageToken":"2"}`
	const more = `{"disks":[{"name":"projects/p/disks/3","displayName":"data","sizeGib":500,"attachedVm":"virtual-machines/1"}]}`
	for _, tc := range []struct {
		name  string
		args  []string
		disks []string
		want  []string
	}{
		{"kept", nil, []string{disks, more}, []string{"These disks are kept, and they are still billed:", "system, 40 GiB (projects/p/disks/1), boot disk", "data, 500 GiB (projects/p/disks/3)", "add --delete-disks"}},
		{"deleted", []string{"--delete-disks"}, []string{disks, more}, []string{"These disks are deleted with the VM, and everything on them is lost:", "system, 40 GiB", "data, 500 GiB"}},
		{"kept, not listed", nil, []string{refusal + "permission_denied not allowed"}, []string{"are kept, and they are still billed", "could not be listed: not allowed"}},
		{"deleted, not listed", []string{"--delete-disks"}, []string{refusal + "permission_denied not allowed"}, []string{"Every disk of the VM is deleted with it", "could not be listed: not allowed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, map[string][]string{"GetVirtualMachine": {monthlyRunningVM}, "ListDisks": tc.disks, "DeleteVirtualMachine": {`{}`}})
			api.stdin = "y\n"
			got := api.run(t, append([]string{"vm", "delete", "virtual-machines/1"}, tc.args...)...)
			if got.code != 0 || len(api.sent("DeleteVirtualMachine")) != 1 {
				t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
			}
			requireText(t, "stderr", got.stderr, append(tc.want, "Delete VM virtual-machines/1")...)
			if strings.Contains(got.stderr, "other") {
				t.Fatalf("a disk of no VM is named:\n%s", got.stderr)
			}
		})
	}
}

func TestDeletedVMs(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"ListDeletedVirtualMachines": {`{"virtualMachines":[{"name":"virtual-machines/9","hostname":"old","vcpus":2,"ramGib":4,"createTimeUnix":"1700000000","deleteTimeUnix":"1700003600","addresses":[{"address":"192.0.2.7"}],"spendMinorDecimal":"1234","currency":"USD","spendPending":true}],"nextPageToken":"more"}`}})
	got := api.run(t, "vm", "list", "--deleted")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "stdout", got.stdout, "old", "192.0.2.7", "2023-11-14 23:13:20", "$12.34 so far")
	requireText(t, "all output", got.stdout+got.stderr, "more")
}

func TestImages(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"ListImages": {`{"images":[{"id":"ubuntu-24-04","label":"Ubuntu 24.04 LTS","defaultUser":"ubuntu"}]}`}})
	got := api.run(t, "vm", "image", "list")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "stdout", got.stdout, "ubuntu-24-04", "Ubuntu 24.04 LTS", "ubuntu")
}

func TestConsoleSaysHowToConnect(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"OpenConsole": {`{"websocketPath":"/v1/console/abc","token":"abc","expiresAtUnix":"1800000000"}`}})
	got := api.run(t, "vm", "console", "virtual-machines/1", "--type", "vnc")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "stdout", got.stdout, strings.Replace(api.url, "http://", "ws://", 1)+"/v1/console/abc", "Authorization: Bearer", "before 2027-01-15 08:00:00 UTC", "one connection")
	requireText(t, "the request", api.only(t, "OpenConsole").body, "CONSOLE_TYPE_VNC")

	if got := api.run(t, "vm", "console", "virtual-machines/1", "--type", "vcn"); got.code != exitInvalid || len(api.calls) != 1 {
		t.Fatalf("a mistyped type: code %d, calls %+v", got.code, api.calls)
	}
}

func TestVMMetricsShowValues(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVMMetrics": {`{"series":[{"metric":"cpu_utilization_pct","samples":[{"timestampUnix":"1700000000","value":10},{"timestampUnix":"1700000060","value":30}]},{"metric":"memory_used_bytes","samples":[{"timestampUnix":"1700000060","value":3221225472}]},{"metric":"net_rx_bps"}]}`}})
	got := api.run(t, "vm", "metrics", "virtual-machines/1")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	lines := strings.Split(got.stdout, "\n")
	for i, want := range []string{"METRIC UNIT LATEST MIN AVERAGE MAX SAMPLES LAST_SAMPLE(UTC)", "cpu_utilization_pct percent 30.00 10.00 20.00 30.00 2 2023-11-14 22:14:20",
		"memory_used_bytes GiB 3.00 3.00 3.00 3.00 1 2023-11-14 22:14:20", "net_rx_bps MB/s - - - - 0 -"} {
		if row := strings.Join(strings.Fields(lines[i]), " "); row != want {
			t.Errorf("line %d is %q, want %q", i, row, want)
		}
	}
}

func TestAutorenewNeedsAnAnswer(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"SetVMAutorenew": {`{}`}})
	got := api.run(t, "vm", "autorenew", "virtual-machines/1")
	if got.code != exitInvalid || len(api.calls) != 0 {
		t.Fatalf("code %d, calls %+v", got.code, api.calls)
	}
	requireText(t, "stderr", got.stderr, "--enabled=true", "--enabled=false")
	for _, value := range []string{"true", "false"} {
		if got := api.run(t, "vm", "autorenew", "virtual-machines/1", "--enabled="+value); got.code != 0 {
			t.Fatal(got.stderr)
		}
	}
	if calls := api.sent("SetVMAutorenew"); len(calls) != 2 || !strings.Contains(calls[0].body, `"autorenew":true`) || strings.Contains(calls[1].body, "autorenew") {
		t.Fatalf("calls %+v", calls)
	}
}

func TestCreateNeedsABootSource(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}})
	got := api.run(t, "vm", "create", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example", "--disk-size-gib", "40")
	if got.code != exitInvalid || len(api.calls) != 0 {
		t.Fatalf("code %d, calls %+v", got.code, api.calls)
	}
	requireText(t, "stderr", got.stderr, "nothing was sent", "--image", "metalhost vm image list")
}

// A comma begins the next pair, as it always did. A value that has one is written in quotes, and one
// written without them is refused instead of being cut short.
func TestLabelValuesKeepTheirCommas(t *testing.T) {
	for _, tc := range []struct {
		method, answer string
		args           []string
	}{
		{"CreateVirtualMachine", pendingCreate, createArgs()},
		{"CreateDisk", `{}`, []string{"disk", "create", "--size-gib", "10"}},
		{"CreateFileShare", `{}`, []string{"file-share", "create", "--size-gib", "10"}},
		{"CreateSSHKey", `{}`, []string{"vm", "ssh-key", "create", "--id", "k", "--public-key", "ssh-ed25519 AAAA"}},
	} {
		api := newFakeAPI(t, map[string][]string{tc.method: {tc.answer}})
		if got := api.run(t, append(tc.args, "--label", "team=web", "--annotation", `"note=a,b"`)...); got.code != 0 {
			t.Fatal(got.stderr)
		}
		requireText(t, tc.method, api.only(t, tc.method).body, `"team":"web"`, `"note":"a,b"`)
		if got := api.run(t, append(tc.args, "--annotation", "note=a,b")...); got.code != exitInvalid || len(api.calls) != 1 {
			t.Fatalf("a cut value was sent: code %d\n%s", got.code, got.stderr)
		}
	}
}

func TestPasswordFromStandardInput(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}})
	api.stdin = "a secret\n"
	if got := api.run(t, createArgs("--user", "me", "--password-stdin")...); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "CreateVirtualMachine").body, `"password":"a secret"`)

	api.stdin = ""
	if got := api.run(t, createArgs("--password-stdin")...); got.code != exitInvalid || len(api.calls) != 1 {
		t.Fatalf("without a password: code %d, calls %+v", got.code, api.calls)
	}
}

func TestSSHKeyDeleteAsksAtATerminal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		stdin    string
		args     []string
		deleted  int
	}{
		{"no", true, "n\n", nil, 0}, {"yes", true, "y\n", nil, 1}, {"--yes", true, "", []string{"--yes"}, 1}, {"in a script", false, "", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asTerminal(t, tc.terminal)
			api := newFakeAPI(t, map[string][]string{"DeleteSSHKey": {`{}`}, "ListSSHKeys": {`{"sshKeys":[{"name":"projects/p/ssh-keys/k"}]}`}})
			api.stdin = tc.stdin
			got := api.run(t, append([]string{"vm", "ssh-key", "delete", "projects/p/ssh-keys/k"}, tc.args...)...)
			if len(api.sent("DeleteSSHKey")) != tc.deleted || (got.code == 0) != (tc.deleted == 1) {
				t.Fatalf("code %d, calls %+v", got.code, api.calls)
			}
		})
	}
}

func TestDiskUpdateWithoutAChangeIsRefused(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"UpdateDisk": {`{}`}})
	got := api.run(t, "disk", "update", "projects/p/disks/1")
	if got.code != exitInvalid || len(api.calls) != 0 {
		t.Fatalf("code %d, calls %+v", got.code, api.calls)
	}
	requireText(t, "stderr", got.stderr, "nothing was changed", "--display-name")
	if got := api.run(t, "disk", "update", "projects/p/disks/1", "--display-name", "new"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "UpdateDisk").body, `"updateMask":"displayName"`)
}

func TestCapacityListsTheCPUClasses(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVMCapacity": {`{"datacenters":[{"datacenterName":"datacenters/d","status":"READY","byCpuClass":[{"cpuClass":"example","freeVcpu":"100","freeRamGib":"400","maxNodeFreeVcpu":"32","maxNodeFreeRamGib":"128","gpus":[{"gpuModel":"h100","free":2}]}]}]}`}})
	got := api.run(t, "catalog", "capacity")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "stdout", got.stdout, "CPU_CLASS", "example", "100", "400", "32 vCPUs, 128 GiB", "2 x h100")
}

func TestQuoteWithAGPU(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"QuoteVirtualMachine": {vmPrices}})
	if got := api.run(t, "catalog", "pricing", "quote", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example", "--gpu-model", "h100", "--gpu-count", "2"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "QuoteVirtualMachine").body, `"gpuModel":"h100"`, `"gpuCount":2`)
}
