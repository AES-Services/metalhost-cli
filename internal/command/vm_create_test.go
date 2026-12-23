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
	monthlyVM = "metadata: {name: web-1, project: projects/p}\nspec: {region: datacenters/d, compute: {vcpus: 2}, billing: {mode: BILLING_MODE_MONTHLY_1}}\n"
	hourlyVM  = "metadata: {name: web-1, project: projects/p}\nspec: {region: datacenters/d, compute: {vcpus: 2}}\n"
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
	if got := run("apply", "-f", file, "--idempotency-key", "mine"); got.code != 0 || len(api.bought) != 1 {
		t.Fatalf("code %d, %d VMs bought:\n%s", got.code, len(api.bought), got.stderr)
	}
}

func TestApplyWithoutAnAdvancePayment(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)

	// Billed by the hour: every run is a new VM, as it always was.
	for range 2 {
		if got := run("apply", "-f", vmManifest(t, hourlyVM)); got.code != 0 || got.stderr != "" {
			t.Fatalf("code %d:\n%s", got.code, got.stderr)
		}
	}
	if len(api.bought) != 2 || api.keys[0] != "" || api.keys[1] != "" {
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

func TestCreateHasAKeyWhenItIsPaidInAdvance(t *testing.T) {
	api := &purchaseAPI{}
	run := vmCommand(t, api)
	args := []string{"create", "--project", "projects/p", "--region", "datacenters/d", "--vcpus", "2", "--ram-gib", "4", "--cpu-class", "example"}

	if got := run(args...); got.code != 0 || api.keys[0] != "" {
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
		{"with a key", monthlyVM, connect.NewError(connect.CodeUnavailable, errors.New("connection lost")), exitUnavailable,
			[]string{"we do not know whether the VM was created (connection lost)", "Run the same command again with --idempotency-key vm-apply/web-1; it will not create a second VM"}},
		{"without a key", hourlyVM, connect.NewError(connect.CodeInternal, errors.New("please try again")), exitUnavailable,
			[]string{"we do not know whether the VM was created (please try again)", "Check with `metalhost vm list` before you try again"}},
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
