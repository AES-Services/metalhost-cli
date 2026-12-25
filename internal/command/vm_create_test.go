package command

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/compute/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/compute/v1/computev1connect"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/ops/v1"
)

// purchaseAPI is a fake API with the server's rules for idempotency keys: a VM that is paid for in
// advance or takes a reserved address needs one, and a key used before is answered with its first
// create, or refused when the manifest is another one.
type purchaseAPI struct {
	computev1connect.UnimplementedComputeServiceHandler

	keys   []string // of every request
	bought []*computev1.VirtualMachineManifest
	byKey  map[string]*computev1.VirtualMachineManifest

	fail  error            // the answer to every create
	ended *opsv1.Operation // the answer to a key used before
	vmErr error            // the answer to a read of the VM
	read  []string
}

func (a *purchaseAPI) CreateVirtualMachine(_ context.Context, r *connect.Request[computev1.CreateVirtualMachineRequest]) (*connect.Response[computev1.CreateVirtualMachineResponse], error) {
	key, manifest := r.Header().Get("Idempotency-Key"), r.Msg.GetManifest()
	a.keys = append(a.keys, key)
	if a.fail != nil {
		return nil, a.fail
	}
	monthly := manifest.GetSpec().GetBilling().GetMode() > computev1.BillingMode_BILLING_MODE_HOURLY
	if key == "" && (monthly || manifest.GetSpec().GetNetwork().GetPublicIpName() != "") {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("Idempotency-Key is required"))
	}
	op := &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_PENDING}
	if first := a.byKey[key]; first != nil {
		if !proto.Equal(first, manifest) {
			return nil, connect.NewError(connect.CodeAborted, errors.New("Idempotency-Key was already used with a different VM manifest"))
		}
		if a.ended != nil {
			op = a.ended
		}
		return connect.NewResponse(&computev1.CreateVirtualMachineResponse{Operation: op}), nil
	}
	a.bought = append(a.bought, manifest)
	if key != "" {
		a.byKey[key] = manifest
	}
	return connect.NewResponse(&computev1.CreateVirtualMachineResponse{Operation: op}), nil
}

func (a *purchaseAPI) GetVirtualMachine(_ context.Context, r *connect.Request[computev1.GetVirtualMachineRequest]) (*connect.Response[computev1.GetVirtualMachineResponse], error) {
	a.read = append(a.read, r.Msg.GetName())
	if a.vmErr != nil {
		return nil, a.vmErr
	}
	return connect.NewResponse(&computev1.GetVirtualMachineResponse{VirtualMachine: &computev1.VirtualMachine{Name: r.Msg.GetName()}}), nil
}

// vmCommand returns a runner for `metalhost vm` against api.
func vmCommand(t *testing.T, api *purchaseAPI) func(args ...string) cliResult {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_ORGANIZATION", "METALHOST_PROJECT", "METALHOST_REGION", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	api.byKey = map[string]*computev1.VirtualMachineManifest{}
	mux := http.NewServeMux()
	mux.Handle(computev1connect.NewComputeServiceHandler(api))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return func(args ...string) cliResult {
		t.Helper()
		return runCLI(t, "", append([]string{"--endpoint", server.URL, "vm"}, args...)...)
	}
}

const (
	monthlyVM = "metadata: {name: web-1, project: projects/p}\nspec: {region: datacenters/d, compute: {vcpus: 2}, boot: {image: ubuntu-24-04, disk_gib: 40}, billing: {mode: BILLING_MODE_MONTHLY_1}}\n"
	hourlyVM  = "metadata: {name: web-1, project: projects/p}\nspec: {region: datacenters/d, compute: {vcpus: 2}, boot: {image: ubuntu-24-04, disk_gib: 40}}\n"
)

func vmManifest(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var uuidKey = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestApplyBuysAMonthlyVMOnce(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)
	file := vmManifest(t, monthlyVM)
	for range 2 {
		got := run("apply", "-f", file)
		if got.code != 0 {
			t.Fatalf("code %d:\n%s", got.code, got.stderr)
		}
		requireText(t, "stderr", got.stderr, "Idempotency key vm-apply/web-1, from metadata.name", "run the same command again: it will not buy a second VM")
	}
	if len(api.bought) != 1 || len(api.keys) != 2 {
		t.Fatalf("%d VMs bought with %d requests", len(api.bought), len(api.keys))
	}

	// An edited manifest is not a second purchase either: names are not unique, so the server would sell one.
	got := run("apply", "-f", vmManifest(t, strings.Replace(monthlyVM, "vcpus: 2", "vcpus: 4", 1)))
	if got.code != exitGeneric || len(api.bought) != 1 {
		t.Fatalf("code %d, %d VMs bought:\n%s", got.code, len(api.bought), got.stderr)
	}
	requireText(t, "stderr", got.stderr, "nothing new was created: Idempotency-Key was already used with a different VM manifest (key vm-apply/web-1).",
		"cannot change one", "use another --idempotency-key")

	// Another name and a key of one's own are both a purchase of their own.
	if got := run("apply", "-f", vmManifest(t, strings.Replace(monthlyVM, "web-1", "web-2", 1))); got.code != 0 || len(api.bought) != 2 {
		t.Fatalf("code %d, %d VMs bought:\n%s", got.code, len(api.bought), got.stderr)
	}
	if got := run("apply", "-f", file, "--idempotency-key", "second"); got.code != 0 || len(api.bought) != 3 || api.keys[len(api.keys)-1] != "second" {
		t.Fatalf("code %d, %d VMs bought, keys %q:\n%s", got.code, len(api.bought), api.keys, got.stderr)
	}
}

func TestApplyOfAMonthlyVMWithoutAName(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)
	file := vmManifest(t, strings.Replace(monthlyVM, "name: web-1, ", "", 1))
	got := run("apply", "-f", file)
	if got.code != exitInvalid || len(api.keys) != 0 {
		t.Fatalf("code %d, %d requests:\n%s", got.code, len(api.keys), got.stderr)
	}
	requireText(t, "stderr", got.stderr, "nothing was sent", "metadata.name", "--idempotency-key")
	if strings.Contains(got.stderr, "price") {
		t.Fatalf("a VM that cannot be bought was priced:\n%s", got.stderr)
	}
	if got := run("apply", "-f", file, "--idempotency-key", "mine"); got.code != 0 || len(api.bought) != 1 {
		t.Fatalf("code %d, %d VMs bought:\n%s", got.code, len(api.bought), got.stderr)
	}
}

func TestApplyWithoutAnAdvancePayment(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)

	// Billed by the hour: every run is a new VM, as it always was. Its key is only said when the
	// answer is lost.
	for range 2 {
		if got := run("apply", "-f", vmManifest(t, hourlyVM)); got.code != 0 || got.stderr != "" {
			t.Fatalf("code %d:\n%s", got.code, got.stderr)
		}
	}
	if len(api.bought) != 2 || !uuidKey.MatchString(api.keys[0]) || !uuidKey.MatchString(api.keys[1]) || api.keys[0] == api.keys[1] {
		t.Fatalf("%d VMs, keys %q", len(api.bought), api.keys)
	}

	// A reserved address needs a key. It is not made from the name: the VM may be created again with
	// the same address after it was deleted.
	reserved := vmManifest(t, strings.Replace(hourlyVM, "compute:", "network: {public_ip_name: projects/p/public-ips/a, expected_public_ip_generation: 1}, compute:", 1))
	got := run("apply", "-f", reserved)
	key := api.keys[len(api.keys)-1]
	if got.code != 0 || !uuidKey.MatchString(key) {
		t.Fatalf("code %d, key %q:\n%s", got.code, key, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "pass --idempotency-key "+key+" to retry this create")
}

func TestCreateHasAKeyAndSaysItWhenItIsPaidInAdvance(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)
	args := []string{"create", "--project", "projects/p", "--region", "datacenters/d", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example", "--image", "ubuntu-24-04", "--disk-size-gib", "40"}

	if got := run(args...); got.code != 0 || !uuidKey.MatchString(api.keys[0]) || got.stderr != "" {
		t.Fatalf("by the hour: code %d, key %q:\n%s", got.code, api.keys[0], got.stderr)
	}
	got := run(append(args, "--billing-mode", "monthly-3")...)
	if got.code != 0 || !uuidKey.MatchString(api.keys[1]) {
		t.Fatalf("monthly: code %d, key %q:\n%s", got.code, api.keys[1], got.stderr)
	}
	requireText(t, "stderr", got.stderr, "pass --idempotency-key "+api.keys[1]+" to retry this create")
	if got := run(append(args, "--billing-mode", "monthly-3", "--idempotency-key", api.keys[1])...); got.code != 0 || len(api.bought) != 2 {
		t.Fatalf("again: code %d, %d VMs bought:\n%s", got.code, len(api.bought), got.stderr)
	}
}

func TestCreateWithoutAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, manifest string
		fail           error
		code           int
		want           []string
	}{
		{"paid in advance", monthlyVM, connect.NewError(connect.CodeUnavailable, errors.New("connection lost")), exitUnavailable,
			[]string{"we do not know whether the VM was created (connection lost)", "Run the same command again with --idempotency-key vm-apply/web-1; it will not create a second VM"}},
		{"by the hour", hourlyVM, connect.NewError(connect.CodeInternal, errors.New("please try again")), exitUnavailable,
			[]string{"we do not know whether the VM was created (please try again)", "it will not create a second VM"}},
		{"refused", monthlyVM, connect.NewError(connect.CodeFailedPrecondition, errors.New("the wallet is empty")), exitInvalid,
			[]string{"the wallet is empty"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &purchaseAPI{fail: tc.fail}
			got := vmCommand(t, api)("apply", "-f", vmManifest(t, tc.manifest))
			if got.code != tc.code || len(api.keys) != 1 {
				t.Fatalf("code %d, %d requests:\n%s", got.code, len(api.keys), got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want...)
			if tc.code == exitInvalid && strings.Contains(got.stderr, "do not know") {
				t.Fatalf("a refusal is not unknown:\n%s", got.stderr)
			}
		})
	}
}

func TestCreateWithTheKeyOfACreateThatEnded(t *testing.T) {
	const another = "To create another VM, use another --idempotency-key."
	notFound := connect.NewError(connect.CodeNotFound, errors.New("not found"))
	hidden := connect.NewError(connect.CodePermissionDenied, errors.New("not allowed"))
	made := map[string]string{"virtual_machine_name": "virtual-machines/id-1"}
	for _, tc := range []struct {
		name  string
		ended *opsv1.Operation
		vmErr error
		code  int
		want  string
	}{
		{"failed", &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_FAILED, Metadata: made}, nil, exitInvalid, "key vm-apply/web-1 ended earlier, in state FAILED"},
		{"cancelled", &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_CANCELLED}, nil, exitInvalid, "in state CANCELLED"},
		{"the VM is there", &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_SUCCEEDED, Metadata: made}, nil, 0, "Nothing new was created or paid for"},
		{"the VM is deleted", &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_SUCCEEDED, Metadata: made}, notFound, exitInvalid, "virtual-machines/id-1, no longer exists"},
		{"the VM cannot be read", &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_SUCCEEDED, Metadata: made}, hidden, 0, "Nothing new was created or paid for"},
		{"the VM is not named", &opsv1.Operation{Name: "operations/create", State: opsv1.State_STATE_SUCCEEDED}, notFound, 0, "Nothing new was created or paid for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &purchaseAPI{ended: tc.ended, vmErr: tc.vmErr}
			run := vmCommand(t, api)
			file := vmManifest(t, monthlyVM)
			if got := run("apply", "-f", file); got.code != 0 || strings.Contains(got.stderr, "othing new") {
				t.Fatalf("the first run: code %d:\n%s", got.code, got.stderr)
			}
			got := run("apply", "-f", file)
			if got.code != tc.code || len(api.bought) != 1 {
				t.Fatalf("code %d, %d VMs bought:\n%s", got.code, len(api.bought), got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want, another)
			requireText(t, "stdout", got.stdout, "operations/create")
		})
	}
}

func TestApplyRefusesAFlagThatDiffersFromTheManifest(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"project", []string{"--project", "projects/other"}, []string{"--project says projects/other", "metadata.project in the manifest says projects/p"}},
		{"region", []string{"--region", "datacenters/other"}, []string{"--region says datacenters/other", "spec.region in the manifest says datacenters/d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &purchaseAPI{}
			got := vmCommand(t, api)(append([]string{"apply", "-f", vmManifest(t, hourlyVM)}, tc.args...)...)
			if got.code != exitInvalid || len(api.keys) != 0 {
				t.Fatalf("code %d, %d requests:\n%s", got.code, len(api.keys), got.stderr)
			}
			requireText(t, "stderr", got.stderr, append(tc.want, "nothing was sent")...)
		})
	}
}

func TestApplyFillsWhatTheManifestLeavesOut(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)
	bare := vmManifest(t, strings.NewReplacer(", project: projects/p", "", "region: datacenters/d, ", "").Replace(hourlyVM))
	place := func() string {
		m := api.bought[len(api.bought)-1]
		return m.GetMetadata().GetProject() + " " + m.GetSpec().GetRegion()
	}
	if got := run("apply", "-f", bare, "--project", "projects/flag", "--region", "datacenters/flag"); got.code != 0 || place() != "projects/flag datacenters/flag" {
		t.Fatalf("flags: code %d:\n%s", got.code, got.stderr)
	}
	if got := run("apply", "-f", vmManifest(t, hourlyVM), "--project", "projects/p", "--region", "datacenters/d"); got.code != 0 {
		t.Fatalf("the same values: code %d:\n%s", got.code, got.stderr)
	}
	t.Setenv("METALHOST_PROJECT", "projects/profile")
	t.Setenv("METALHOST_REGION", "datacenters/profile")
	if got := run("apply", "-f", bare); got.code != 0 || place() != "projects/profile datacenters/profile" {
		t.Fatalf("defaults: code %d:\n%s", got.code, got.stderr)
	}
	if got := run("apply", "-f", vmManifest(t, hourlyVM)); got.code != 0 || place() != "projects/p datacenters/d" {
		t.Fatalf("defaults that differ from the manifest: code %d:\n%s", got.code, got.stderr)
	}
}

func TestApplyTakesOneVMWithABootSource(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, want string
	}{
		{"two VMs", hourlyVM + "---\n" + hourlyVM, "more than one document"},
		{"no boot source", strings.Replace(hourlyVM, "boot: {image: ubuntu-24-04, disk_gib: 40}", "boot: {disk_gib: 40}", 1), "spec.boot"},
		{"empty", "---\n", "the manifest is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &purchaseAPI{}
			got := vmCommand(t, api)("apply", "-f", vmManifest(t, tc.manifest))
			if got.code != exitInvalid || len(api.keys) != 0 {
				t.Fatalf("code %d, %d requests:\n%s", got.code, len(api.keys), got.stderr)
			}
			requireText(t, "stderr", got.stderr, "nothing was sent", tc.want)
		})
	}
	api := &purchaseAPI{}
	if got := vmCommand(t, api)("apply", "-f", vmManifest(t, "---\n"+hourlyVM+"---\n")); got.code != 0 || len(api.bought) != 1 {
		t.Fatalf("one VM between separators: code %d:\n%s", got.code, got.stderr)
	}
}

func TestCreateLeavesSSHOpenOnlyWhenWanted(t *testing.T) {
	size := []string{"vm", "create", "--vcpus", "1", "--ram-gib", "2", "--cpu-class", "c", "--image", "i", "--disk-size-gib", "10"}
	for flag, want := range map[string]string{"": "", "--allow-ssh=false": `"allowSsh":false`, "--allow-ssh": `"allowSsh":true`} {
		api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {`{}`}})
		args := size
		if flag != "" {
			args = append(append([]string{}, size...), flag)
		}
		if got := api.run(t, args...); got.code != 0 {
			t.Fatal(got.stderr)
		}
		body := api.only(t, "CreateVirtualMachine").body
		if !strings.Contains(body, want) || want == "" && strings.Contains(body, "allowSsh") {
			t.Fatalf("%q sent %s", flag, body)
		}
	}
	api := newFakeAPI(t, map[string][]string{})
	requireCode(t, api.run(t, append(append([]string{}, size...), "--allow-ssh", "--private-only")...), 2)
}

func TestCreateReadsTheGenerationOfAReservedAddress(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {`{}`}, "GetPublicIp": {`{"publicIp":{"generation":"7"}}`},
		"ListPublicIps": {`{"publicIps":[{"name":"projects/p/public-ips/1","ipAddress":"203.0.113.7"}]}`}})
	size := []string{"vm", "create", "--vcpus", "1", "--ram-gib", "2", "--cpu-class", "c", "--image", "i", "--disk-size-gib", "10", "--public-ip", "203.0.113.7"}
	got := api.run(t, size...)
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "CreateVirtualMachine").body, `"publicIpName":"projects/p/public-ips/1"`, `"expectedPublicIpGeneration":"7"`)
	requireText(t, "stderr", got.stderr, "--public-ip-generation 7", "--idempotency-key")

	if got := api.run(t, append(size, "--public-ip-generation", "5")...); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the retry", api.sent("CreateVirtualMachine")[1].body, `"expectedPublicIpGeneration":"5"`)
}

func TestResizeKeepsTheClassOfTheVM(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVirtualMachine": {`{"virtualMachine":{"name":"virtual-machines/1","cpuClass":"cascadelake"}}`},
		"QuoteVirtualMachineResize": {`{}`}, "ResizeVirtualMachine": {`{}`}})
	if got := api.run(t, "vm", "resize", "virtual-machines/1", "--vcpus", "4", "--ram-gib", "8", "--yes"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "ResizeVirtualMachine").body, `"cpuClass":"cascadelake"`)
}

func TestForwardingTakesTheAddress(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateFirewallRule": {`{}`}, "ListPublicIps": {`{"publicIps":[{"name":"projects/p/public-ips/1","ipAddress":"203.0.113.7"}]}`}})
	if got := api.run(t, "firewall", "create", "--vm", "virtual-machines/1", "--port", "2222:22/tcp", "--forward-public-ip", "203.0.113.7"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "CreateFirewallRule").body, `"forwardingPublicIp":"projects/p/public-ips/1"`)
}

func TestAWebhookTakesAShortName(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateSubscription": {`{"secret":"s"}`}})
	if got := api.run(t, "webhook", "create", "--name", "builds", "--url", "https://hooks.example.com/x", "--event", "compute.vm.*"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	if got := api.run(t, "webhook", "create-from-file", "--name", "builds", "--url", "https://hooks.example.com/x", "--secret-file", filepath.Join(t.TempDir(), "secret")); got.code != 0 {
		t.Fatal(got.stderr)
	}
	for _, call := range api.sent("CreateSubscription") {
		requireText(t, "the request", call.body, `"name":"webhook-subscriptions/builds"`)
	}
}

func TestARetryWithAReservedAddressNamesItsGeneration(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVirtualMachine": {refusal + "unavailable connection lost", refusal + "aborted Idempotency-Key was already used with a different VM request"},
		"GetPublicIp": {`{"publicIp":{"generation":"7"}}`, `{"publicIp":{"generation":"8"}}`}})
	args := []string{"vm", "create", "--vcpus", "1", "--ram-gib", "2", "--cpu-class", "c", "--image", "i", "--disk-size-gib", "10",
		"--public-ip", "projects/p/public-ips/1", "--idempotency-key", "k"}
	lost := api.run(t, args...)
	requireCode(t, lost, exitUnavailable)
	requireText(t, "the lost answer", lost.stderr, "--idempotency-key k", "Add --public-ip-generation 7 as well")

	refused := api.run(t, args...)
	if refused.code == 0 {
		t.Fatal("a refused create must fail")
	}
	requireText(t, "the refusal", refused.stderr, "add the --public-ip-generation that it printed", "metalhost vm list")

	stated := api.run(t, append(args, "--public-ip-generation", "7")...)
	if strings.Contains(stated.stderr, "that it printed") {
		t.Fatalf("the generation was given:\n%s", stated.stderr)
	}
}

func TestCreateRefusesAnAddressItCannotTake(t *testing.T) {
	size := []string{"vm", "create", "--vcpus", "1", "--ram-gib", "2", "--cpu-class", "c", "--image", "i", "--disk-size-gib", "10", "--public-ip", "projects/p/public-ips/1"}
	api := newFakeAPI(t, map[string][]string{"GetPublicIp": {`{"publicIp":{}}`}})
	got := api.run(t, size...)
	requireCode(t, got, 2)
	requireText(t, "stderr", got.stderr, "this address is not reserved")
	for _, generation := range []string{"0", "-3"} {
		api := newFakeAPI(t, nil)
		requireCode(t, api.run(t, append(append([]string{}, size...), "--public-ip-generation", generation)...), 2)
		if len(api.calls) != 0 {
			t.Fatalf("sent %v", api.calls)
		}
	}
}

func TestResizeOfAVMWithoutAClass(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetVirtualMachine": {`{"virtualMachine":{"name":"virtual-machines/1"}}`}})
	got := api.run(t, "vm", "resize", "virtual-machines/1", "--vcpus", "4", "--ram-gib", "8", "--yes")
	requireCode(t, got, 2)
	requireText(t, "stderr", got.stderr, "Give it with --cpu-class")
	api.only(t, "GetVirtualMachine")
}

func TestAWebhookNameIsLookedUpAtTheGivenAPI(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"UpdateSubscription": {`{}`},
		"ListSubscriptions": {`{"subscriptions":[{"name":"webhook-subscriptions/builds"}]}`}})
	got := runCLI(t, "", "--project", "projects/p", "webhook", "update", "builds", "--endpoint", api.url, "--url", "https://hooks.example.com/x")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "UpdateSubscription").body, `"name":"webhook-subscriptions/builds"`, `"endpointUrl":"https://hooks.example.com/x"`)
}
