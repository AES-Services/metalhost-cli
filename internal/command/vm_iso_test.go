package command

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
)

const (
	testISO = "baremetal-isos/orgs/acme/installer.iso"
	isoList = `{"maxIsos":5,"isos":[{"objectKey":"` + testISO + `","filename":"installer.iso","status":"READY"},{"objectKey":"baremetal-isos/orgs/acme/other.iso","filename":"other.iso","status":"IMPORTING"}]}`
)

func createFrom(args ...string) []string {
	return append([]string{"vm", "create", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example"}, args...)
}

func TestCreateFromAnISO(t *testing.T) {
	for _, tc := range []struct {
		name, iso string
		lists     int
	}{
		{"by its file name", "installer.iso", 1},
		{"by its object key", testISO, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, map[string][]string{"ListBareMetalISOs": {isoList}, "CreateVirtualMachine": {pendingCreate}})
			got := api.run(t, createFrom("--install-iso", tc.iso, "--disk-size-gib", "40")...)
			if got.code != 0 || len(api.sent("ListBareMetalISOs")) != tc.lists {
				t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
			}
			requireText(t, "the request", api.only(t, "CreateVirtualMachine").body, `"installIso":"`+testISO+`"`, `"diskGib":40`)
			if strings.Contains(got.stderr, "cloud-init") {
				t.Fatalf("no login was asked for:\n%s", got.stderr)
			}
		})
	}
}

func TestCreateFromAnISOThatIsNotSent(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		want []string
	}{
		{"with an image", []string{"--install-iso", testISO, "--disk-size-gib", "40", "--image", "ubuntu-24-04"}, exitInvalid, []string{"at most one of --image, --boot-url, --boot-disk-name, or --install-iso"}},
		{"with a disk", []string{"--install-iso", testISO, "--disk-size-gib", "40", "--boot-disk-name", "projects/p/disks/1"}, exitInvalid, []string{"at most one of"}},
		{"without a size", []string{"--install-iso", testISO}, exitInvalid, []string{"--disk-size-gib must be at least 1"}},
		{"not in the library", []string{"--install-iso", "instaler.iso", "--disk-size-gib", "40"}, exitNotFound, []string{`no ISO "instaler.iso"`, "`metalhost baremetal iso list` shows what there is"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, map[string][]string{"ListBareMetalISOs": {isoList}, "CreateVirtualMachine": {pendingCreate}})
			got := api.run(t, createFrom(tc.args...)...)
			if got.code != tc.code || len(api.sent("CreateVirtualMachine")) != 0 {
				t.Fatalf("code %d, calls %+v:\n%s", got.code, api.calls, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want...)
		})
	}
}

// Nobody can sign in with a key that the installer never sees, so that is said before the VM is made.
func TestCreateFromAnISOSaysWhatTheInstallerIgnores(t *testing.T) {
	iso := vmManifest(t, "spec: {boot: {install_iso: "+testISO+", disk_gib: 40}, compute: {vcpus: 2}, cloud_init: '#cloud-config'}\n")
	image := []string{"--image", "ubuntu-24-04", "--disk-size-gib", "40", "--ssh-key", "ssh-ed25519 AAAA"}
	for _, tc := range []struct {
		name string
		args []string
		said bool
	}{
		{"SSH key", createFrom("--install-iso", testISO, "--disk-size-gib", "40", "--ssh-key", "ssh-ed25519 AAAA"), true},
		{"manifest with user data", []string{"vm", "apply", "-f", iso}, true},
		{"image", createFrom(image...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {pendingCreate}})
			got := api.run(t, tc.args...)
			api.only(t, "CreateVirtualMachine")
			if got.code != 0 || strings.Contains(got.stderr, "used only if the system you install runs cloud-init") != tc.said {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
		})
	}
}

// Such a create can take most of an hour. With the usual limit --wait would report a failure while the
// create goes on.
func TestWaitForAnISOInstallIsLongEnough(t *testing.T) {
	iso := &computev1.VMBootSpec{InstallIso: testISO, DiskGib: 40}
	for _, tc := range []struct {
		name string
		boot *computev1.VMBootSpec
		args []string
		want time.Duration
	}{
		{"by itself", iso, nil, time.Hour},
		{"a limit of the customer", iso, []string{"--wait-timeout", "5m"}, 5 * time.Minute},
		{"no limit", iso, []string{"--wait-timeout", "0"}, 0},
		{"another VM", &computev1.VMBootSpec{Image: "ubuntu-24-04", DiskGib: 40}, nil, 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &rootOptions{configPath: filepath.Join(t.TempDir(), "config.yaml")}
			cmd := &cobra.Command{}
			addWaitFlags(cmd, opts)
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			prepareISOInstall(cmd, &commandContext{root: opts}, &computev1.VirtualMachineSpec{Boot: tc.boot})
			if opts.waitTimeout != tc.want {
				t.Fatalf("waits %s, want %s", opts.waitTimeout, tc.want)
			}
		})
	}
}

func TestEjectISO(t *testing.T) {
	const (
		vms       = `{"virtualMachines":[{"name":"virtual-machines/1","hostname":"web-1"}]}`
		done      = `{"operation":{"name":"operations/eject","state":"STATE_SUCCEEDED"}}`
		inUse     = `{"operation":{"name":"operations/eject","state":"STATE_FAILED","errorMessage":"The VM still uses the ISO."}}`
		question  = "Eject the ISO of virtual-machines/1? If the VM is running, unmount the ISO in it first. It cannot be inserted into this VM again. [y/N]"
		yes, wait = "--yes", "--wait"
	)
	for _, tc := range []struct {
		name     string
		terminal bool
		answer   string
		args     []string
		end      string
		code     int
		ejected  bool
		stdout   string
		stderr   string
	}{
		{"answered", true, "y\n", nil, "", 0, true, "operations/eject", question},
		{"declined", true, "n\n", nil, "", exitGeneric, false, "", "aborted; nothing was changed\n"},
		{"nobody to answer", false, "", nil, "", exitGeneric, false, "", "To run this without the question, add --yes"},
		{"from a script", false, "", []string{yes}, "", 0, true, "operations/eject", ""},
		{"waiting", false, "", []string{yes, wait}, done, 0, true, "SUCCEEDED", ""},
		{"waiting while the ISO is mounted", false, "", []string{yes, wait}, inUse, exitGeneric, true, "FAILED", "operations/eject failed: The VM still uses the ISO."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asTerminal(t, tc.terminal)
			api := newFakeAPI(t, map[string][]string{"ListVirtualMachines": {vms}, "GetOperation": {tc.end},
				"EjectInstallMedia": {`{"operation":{"name":"operations/eject","state":"STATE_PENDING"}}`}})
			api.stdin = tc.answer
			got := api.run(t, append([]string{"vm", "eject-iso", "web-1"}, tc.args...)...)
			if got.code != tc.code || len(api.sent("EjectInstallMedia")) != map[bool]int{true: 1}[tc.ejected] {
				t.Fatalf("code %d, calls %+v:\n%s%s", got.code, api.calls, got.stdout, got.stderr)
			}
			if tc.ejected {
				requireText(t, "the request", api.only(t, "EjectInstallMedia").body, `"name":"virtual-machines/1"`)
			}
			requireText(t, "stdout", got.stdout, tc.stdout)
			requireText(t, "stderr", got.stderr, tc.stderr)
		})
	}
}

func TestGetVMShowsItsISO(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVirtualMachine": {`{"virtualMachine":{"name":"virtual-machines/1","installMedia":{"objectKey":"` + testISO + `","filename":"installer.iso","state":"INSERTED"}}}`}})
	requireText(t, "stdout", api.run(t, "vm", "get", "virtual-machines/1").stdout, "installMedia.filename:", "installer.iso", "installMedia.state:", "INSERTED")
}

// The other commands take an ISO as the list shows it, too.
func TestISOByItsFileName(t *testing.T) {
	for method, args := range map[string][]string{
		"DeleteBareMetalISO": {"iso", "delete", "--object-key", "installer.iso", "--yes"},
		"AttachBareMetalISO": {"iso", "attach", "web-1", "--object-key", "installer.iso"},
	} {
		api := newFakeAPI(t, map[string][]string{"ListBareMetalISOs": {isoList}, method: {`{}`}})
		if got := api.run(t, append([]string{"baremetal"}, args...)...); got.code != 0 {
			t.Fatalf("%v: code %d:\n%s", args, got.code, got.stderr)
		}
		requireText(t, "the request", api.only(t, method).body, `"objectKey":"`+testISO+`"`)
	}
}

func TestDatacentersSayWhetherTheyTakeAnISO(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"ListDatacenters": {`{"datacenters":[{"name":"datacenters/a","state":"DATACENTER_STATE_READY","vmInstallIsoOffered":true},{"name":"datacenters/b","state":"DATACENTER_STATE_READY"}]}`}})
	table := strings.Join(strings.Fields(api.run(t, "catalog", "datacenter", "list").stdout), " ")
	requireText(t, "stdout", table, "NAME STATE VM_FROM_ISO a READY true b READY false")
}
