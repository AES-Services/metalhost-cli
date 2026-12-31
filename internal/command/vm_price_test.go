package command

import (
	"strings"
	"testing"
)

const (
	pendingCreate = `{"operation":{"name":"operations/1","state":"STATE_PENDING"}}`
	vmPrices      = `{"currency":"USD","monthly1Minor":"4000","monthly3Minor":"11400","monthly6Minor":"22080","monthly12Minor":"42240"}`
)

func createArgs(more ...string) []string {
	return append([]string{"vm", "create", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example", "--image", "ubuntu-24-04", "--disk-size-gib", "40"}, more...)
}

func TestMonthlyVMShowsItsPriceAndAsks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		stdin    string
		args     []string
		created  int
		asked    bool
	}{
		{"at a terminal, yes", true, "y\n", nil, 1, true},
		{"at a terminal, no", true, "n\n", nil, 0, true},
		{"at a terminal, with --yes", true, "", []string{"--yes"}, 1, false},
		{"in a script", false, "", nil, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asTerminal(t, tc.terminal)
			api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}, "QuoteVirtualMachine": {vmPrices}})
			api.stdin = tc.stdin
			got := api.run(t, createArgs(append(tc.args, "--billing-mode", "monthly-12", "--assign-public-ipv4")...)...)
			if (got.code == 0) != (tc.created == 1) || len(api.sent("CreateVirtualMachine")) != tc.created {
				t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "$422.40 before tax for 12 months, charged now")
			if strings.Contains(got.stderr, "Buy it?") != tc.asked {
				t.Fatalf("asked: want %v:\n%s", tc.asked, got.stderr)
			}
			requireText(t, "the priced VM", api.only(t, "QuoteVirtualMachine").body, `"vcpus":2`, `"ramGib":4`, `"cpuClass":"example"`, `"bootDiskGib":40`, `"publicIpv4Count":1`)
		})
	}
}

func TestHourlyVMIsCreatedWithoutAWord(t *testing.T) {
	asTerminal(t, true)
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}})
	got := api.run(t, createArgs()...)
	if got.code != 0 || got.stderr != "" || len(api.calls) != 1 {
		t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
	}
}

func TestMonthlyVMWithoutAPrice(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		args     []string
		created  int
	}{
		{"at a terminal", true, nil, 0},
		{"at a terminal, with --yes", true, []string{"--yes"}, 1},
		{"in a script", false, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asTerminal(t, tc.terminal)
			api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}, "QuoteVirtualMachine": {refusal + "unavailable no prices now"}})
			got := api.run(t, createArgs(append(tc.args, "--billing-mode", "monthly-1")...)...)
			if (got.code == 0) != (tc.created == 1) || len(api.sent("CreateVirtualMachine")) != tc.created {
				t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "price could not be read: no prices now")
		})
	}
}

func TestMonthlyVMOnAnExistingDiskIsPricedWithThatDisk(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}, "QuoteVirtualMachine": {vmPrices}, "GetDisk": {`{"disk":{"name":"projects/p/disks/1","sizeGib":77}}`}})
	got := api.run(t, "vm", "create", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example", "--boot-disk-name", "projects/p/disks/1", "--billing-mode", "monthly-1")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the priced VM", api.only(t, "QuoteVirtualMachine").body, `"bootDiskGib":77`)
}

const monthlyRunningVM = `{"virtualMachine":{"name":"virtual-machines/1","hostname":"web","projectName":"projects/p","state":"RUNNING","billingMode":"BILLING_MODE_MONTHLY_3","commitmentEndAtUnix":"1800000000","vcpus":2,"ramGib":4,"cpuClass":"example","bootDisk":"projects/p/disks/1"}}`

func renewalAPI(t *testing.T, renew ...string) *fakeAPI {
	return newFakeAPI(t, map[string][]string{
		"GetVirtualMachine": {monthlyRunningVM}, "QuoteVirtualMachine": {vmPrices}, "GetDisk": {`{"disk":{"sizeGib":40}}`}, "RenewVMNow": renew,
		"ListPublicIps": {`{"publicIps":[{"targetVm":"virtual-machines/1","state":"ACTIVE"},{"targetVm":"virtual-machines/2","state":"ACTIVE"}],"nextPageToken":"2"}`,
			`{"publicIps":[{"targetVm":"virtual-machines/1","state":"ACTIVE"},{"targetVm":"virtual-machines/1","state":"RELEASING"}]}`},
	})
}

func TestRenewalShowsItsPriceAndAsks(t *testing.T) {
	asTerminal(t, true)
	api := renewalAPI(t, `{}`)
	api.stdin = "n\n"
	got := api.run(t, "vm", "renew", "virtual-machines/1")
	if got.code != exitGeneric || len(api.sent("RenewVMNow")) != 0 {
		t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "Another 3 months of web costs $114.00 before tax, charged now. The current term ends on 2027-01-15.", "Pay for another term?")
	requireText(t, "the priced VM", api.only(t, "QuoteVirtualMachine").body, `"bootDiskGib":40`, `"publicIpv4Count":2`)
}

func TestRenewalWithoutAnAnswerCanBeRepeated(t *testing.T) {
	api := renewalAPI(t, noAnswer)
	got := api.run(t, "vm", "renew", "virtual-machines/1")
	calls := api.sent("RenewVMNow")
	key := calls[0].key
	// The key follows from the end of the term, so a script that only runs the command again is safe too.
	if got.code != exitUnavailable || key != "term-ending-1800000000" {
		t.Fatalf("code %d, key %q:\n%s", got.code, key, got.stderr)
	}
	// Go's HTTP client itself repeats a request that has a key when a used connection ends.
	if calls[len(calls)-1].key != key {
		t.Fatalf("the repeat has another key: %+v", calls)
	}
	requireText(t, "stderr", got.stderr, "Idempotency key "+key, "we do not know whether the VM was renewed", "--idempotency-key "+key+". It is not done twice")

	api.answer("RenewVMNow", `{"chargedAmountMinor":"11400"}`)
	got = api.run(t, "vm", "renew", "virtual-machines/1", "--idempotency-key", key)
	calls = api.sent("RenewVMNow")
	if got.code != 0 || calls[len(calls)-1].key != key {
		t.Fatalf("code %d, calls %+v:\n%s", got.code, calls, got.stderr)
	}
}

func TestRenewalOfAnHourlyVMIsRefused(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVirtualMachine": {`{"virtualMachine":{"name":"virtual-machines/1","billingMode":"BILLING_MODE_HOURLY"}}`}})
	got := api.run(t, "vm", "renew", "virtual-machines/1", "--yes")
	if got.code != exitInvalid || len(api.sent("RenewVMNow")) != 0 {
		t.Fatalf("code %d, calls %+v", got.code, api.calls)
	}
	requireText(t, "stderr", got.stderr, "nothing was charged", "billed by the hour")
}

func TestResizeOfAPrepaidVMAsksAboutTheAmount(t *testing.T) {
	const due = `{"reserved":true,"dueNowMinor":"12345","currency":"USD","termEndUnix":"1800000000"}`
	for _, tc := range []struct {
		name          string
		args          []string
		quote, resize string
		want          []string
	}{
		{"VM", []string{"vm", "resize", "virtual-machines/1", "--vcpus", "4", "--ram-gib", "8", "--cpu-class", "example"}, "QuoteVirtualMachineResize", "ResizeVirtualMachine",
			[]string{"stopped, resized and started again"}},
		{"disk", []string{"disk", "resize", "projects/p/disks/1", "--size-gib", "80"}, "QuoteDiskResize", "ResizeDisk", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asTerminal(t, true)
			api := newFakeAPI(t, map[string][]string{tc.quote: {due}, tc.resize: {`{}`}, "GetVirtualMachine": {monthlyRunningVM}})
			for _, step := range []struct {
				stdin string
				args  []string
				made  int
			}{{"n\n", nil, 0}, {"y\n", nil, 1}, {"", []string{"--yes"}, 2}} {
				api.stdin = step.stdin
				got := api.run(t, append(tc.args, step.args...)...)
				if len(api.sent(tc.resize)) != step.made || (got.code == 0) != (step.stdin != "n\n") {
					t.Fatalf("answer %q: code %d, calls %+v:\n%s", step.stdin, got.code, api.calls, got.stderr)
				}
				requireText(t, "stderr", got.stderr, append(tc.want, "costs $123.45 for the rest of the term, until 2027-01-15, charged now")...)
			}
		})
	}
}

func TestResizeOfAnHourlyVMOnlySaysThatItRestarts(t *testing.T) {
	asTerminal(t, true)
	api := newFakeAPI(t, map[string][]string{"QuoteVirtualMachineResize": {`{"currency":"USD"}`}, "ResizeVirtualMachine": {pendingCreate}, "GetVirtualMachine": {monthlyRunningVM}})
	got := api.run(t, "vm", "resize", "virtual-machines/1", "--vcpus", "4", "--ram-gib", "8", "--cpu-class", "example")
	key := api.only(t, "ResizeVirtualMachine").key
	if got.code != 0 || !uuidKey.MatchString(key) || strings.Contains(got.stderr, "[y/N]") {
		t.Fatalf("code %d, key %q:\n%s", got.code, key, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "The VM is running: it is stopped, resized and started again.")
}

const backupOfAVM = `{"snapshot":{"name":"projects/p/vm-snapshots/1","gpuModel":"h100","gpuCount":1,"volumes":[{"role":"DATA","sizeGib":500},{"role":"BOOT","sizeGib":41}]}}`

func TestMonthlyRestoreHasAKeyAndAPrice(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVmSnapshot": {backupOfAVM}, "QuoteVirtualMachine": {vmPrices}, "CreateVirtualMachineFromBackup": {pendingCreate}})
	got := api.run(t, "vm", "from-backup", "--snapshot", "projects/p/vm-snapshots/1", "--display-name", "r", "--billing-mode", "monthly-1", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example")
	if key := api.only(t, "CreateVirtualMachineFromBackup").key; got.code != 0 || !uuidKey.MatchString(key) {
		t.Fatalf("code %d, key %q:\n%s", got.code, key, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "$40.00 before tax for 1 month")
	requireText(t, "the priced VM", api.only(t, "QuoteVirtualMachine").body, `"bootDiskGib":41`, `"gpuModel":"h100"`)
}

func TestMonthlyRestoreWithoutASizeHasNoPrice(t *testing.T) {
	asTerminal(t, true)
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachineFromBackup": {pendingCreate}})
	args := []string{"vm", "from-backup", "--snapshot", "projects/p/vm-snapshots/1", "--display-name", "r", "--billing-mode", "monthly-1"}
	got := api.run(t, args...)
	if got.code == 0 || len(api.calls) != 0 {
		t.Fatalf("code %d, calls %+v", got.code, api.calls)
	}
	requireText(t, "stderr", got.stderr, "--vcpus, --ram-gib and --cpu-class to see it", "--yes")
	if got := api.run(t, append(args, "--yes")...); got.code != 0 || len(api.sent("CreateVirtualMachineFromBackup")) != 1 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
}

// Each of these is billed on its own, so a repeat after a lost answer has to find the first one.
func TestLostAnswerOfACreateNamesItsKey(t *testing.T) {
	for _, tc := range []struct {
		method string
		args   []string
	}{
		{"CreateVirtualMachine", createArgs()},
		{"CloneVirtualMachine", []string{"vm", "clone", "--source", "virtual-machines/1", "--display-name", "r"}},
		{"CreateVirtualMachineFromBackup", []string{"vm", "from-backup", "--snapshot", "projects/p/vm-snapshots/1", "--display-name", "r"}},
		{"SnapshotVirtualMachine", []string{"vm", "backup", "create", "--vm", "virtual-machines/1", "--display-name", "r"}},
		{"CreateDisk", []string{"disk", "create", "--size-gib", "10"}},
		{"CreateSnapshot", []string{"disk", "backup", "create", "projects/p/disks/1"}},
		{"CreateSnapshotSchedule", []string{"storage", "backup-schedule", "create"}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			api := newFakeAPI(t, map[string][]string{tc.method: {noAnswer}})
			got := api.run(t, tc.args...)
			key := api.only(t, tc.method).key
			if got.code != exitUnavailable || !uuidKey.MatchString(key) {
				t.Fatalf("code %d, key %q:\n%s", got.code, key, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "we do not know whether", "Run the same command again with --idempotency-key "+key)
			if api.run(t, append(tc.args, "--idempotency-key", "mine")...); api.sent(tc.method)[1].key != "mine" {
				t.Fatalf("the given key was not sent: %+v", api.calls)
			}
		})
	}
}

// A file share has no key, so a repeat makes a second one.
func TestLostAnswerOfAFileShareCreateSaysWhereToLook(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateFileShare": {noAnswer}})
	got := api.run(t, "file-share", "create", "--size-gib", "10")
	if got.code != exitUnavailable {
		t.Fatalf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "we do not know whether the file share was created", "metalhost file-share list")
}
