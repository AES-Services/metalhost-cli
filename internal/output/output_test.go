package output

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoregistry"

	baremetalv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1"
	computev1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1" // registers the types listColumns names
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/monitoring/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/ops/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/storage/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/support/v1"
	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1"
)

// TestJSONRendersProtoEnumsAsStrings guards against regressing to encoding/json,
// which serialises proto enums as their integer value (e.g. 2) instead of the
// canonical proto-JSON name (STATE_RUNNING). The dashboard and `vm apply` both
// speak proto-JSON, so the CLI must too.
func TestJSONRendersProtoEnumsAsStrings(t *testing.T) {
	msg := &opsv1.Operation{Name: "operations/abc", State: opsv1.State_STATE_RUNNING}
	var buf bytes.Buffer
	if err := Write(&buf, "json", msg); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "STATE_RUNNING") {
		t.Fatalf("json output should contain enum name STATE_RUNNING, got:\n%s", got)
	}
	if strings.Contains(got, `"state":2`) || strings.Contains(got, `"state": 2`) {
		t.Fatalf("json output leaked the raw enum integer:\n%s", got)
	}
}

// TestYAMLRendersProtoEnumsAsStrings is the YAML counterpart.
func TestYAMLRendersProtoEnumsAsStrings(t *testing.T) {
	msg := &opsv1.Operation{Name: "operations/abc", State: opsv1.State_STATE_SUCCEEDED}
	var buf bytes.Buffer
	if err := Write(&buf, "yaml", msg); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "STATE_SUCCEEDED") {
		t.Fatalf("yaml output should contain enum name STATE_SUCCEEDED, got:\n%s", got)
	}
}

func TestTableListRendersColumns(t *testing.T) {
	resp := &computev1.ListVirtualMachinesResponse{
		VirtualMachines: []*computev1.VirtualMachine{
			{Name: "projects/p/virtual-machines/web-1", State: "RUNNING", DatacenterName: "datacenters/us-dal-1", Vcpus: 4, RamGib: 16},
		},
	}
	var buf bytes.Buffer
	if err := Write(&buf, "table", resp); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{"NAME", "STATE", "RUNNING", "web-1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("table missing %q, got:\n%s", want, got)
		}
	}
	// Resource paths are shortened to their final segment in tables.
	if strings.Contains(got, "projects/p/virtual-machines/web-1") {
		t.Fatalf("table should shorten resource names, got:\n%s", got)
	}
}

// A VM made in the dashboard has a generated id as its name and the name the customer
// typed as its hostname, so the table leads with the hostname and keeps the id beside it.
func TestVMListShowsTheHostnameBesideTheID(t *testing.T) {
	resp := &computev1.ListVirtualMachinesResponse{
		VirtualMachines: []*computev1.VirtualMachine{
			{
				Name:     "projects/p/virtual-machines/019ee2b2-f92e-7924-a60a-8bbd34cfefc2",
				Hostname: "akash-validator", State: "RUNNING", DatacenterName: "datacenters/us-dal-1",
				Vcpus: 4, RamGib: 32, GpuModel: "rtx-4090", GpuCount: 2,
			},
			{Name: "projects/p/virtual-machines/web-2", State: "STOPPED", DatacenterName: "datacenters/us-dal-1", Vcpus: 2, RamGib: 8},
		},
	}
	var buf bytes.Buffer
	if err := Write(&buf, "table", resp); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("want a header and two rows, got:\n%s", buf.String())
	}
	wantHeader := []string{"HOSTNAME", "NAME", "STATE", "DATACENTER", "VCPUS", "RAM(GiB)", "GPU_MODEL", "GPU_COUNT"}
	if got := strings.Fields(lines[0]); strings.Join(got, " ") != strings.Join(wantHeader, " ") {
		t.Fatalf("header = %v, want %v", got, wantHeader)
	}
	wantRow := []string{"akash-validator", "019ee2b2-f92e-7924-a60a-8bbd34cfefc2", "RUNNING", "us-dal-1", "4", "32", "rtx-4090", "2"}
	if got := strings.Fields(lines[1]); strings.Join(got, " ") != strings.Join(wantRow, " ") {
		t.Fatalf("row = %v, want %v", got, wantRow)
	}
	// A VM with no hostname leaves that cell empty and its id stays under NAME.
	nameAt := strings.Index(lines[0], " NAME ") + 1
	if nameAt <= 1 || !strings.HasPrefix(lines[2][nameAt:], "web-2") || strings.TrimSpace(lines[2][:nameAt]) != "" {
		t.Fatalf("a VM without a hostname should have an empty first cell and its id under NAME, got:\n%s", buf.String())
	}
}

// Scripts read ids from quiet output, so a hostname must never appear there.
func TestQuietStillPrintsVMNamesNotHostnames(t *testing.T) {
	resp := &computev1.ListVirtualMachinesResponse{
		VirtualMachines: []*computev1.VirtualMachine{
			{Name: "projects/p/virtual-machines/019ee2b2", Hostname: "akash-validator", State: "RUNNING"},
		},
	}
	var buf bytes.Buffer
	if err := Write(&buf, "name", resp); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(buf.String()); got != "projects/p/virtual-machines/019ee2b2" {
		t.Fatalf("quiet output = %q, want the resource name alone", got)
	}
}

func TestTableEmptyListIsFriendly(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, "table", &computev1.ListVirtualMachinesResponse{}); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(strings.ToLower(got), "no ") {
		t.Fatalf("empty list should be friendly, got: %q", got)
	}
}

func TestQuietPrintsFullNamesOnly(t *testing.T) {
	resp := &computev1.ListVirtualMachinesResponse{
		VirtualMachines: []*computev1.VirtualMachine{
			{Name: "projects/p/virtual-machines/web-1", State: "RUNNING"},
			{Name: "projects/p/virtual-machines/web-2", State: "STOPPED"},
		},
	}
	var buf bytes.Buffer
	if err := Write(&buf, "name", resp); err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(buf.String())
	want := "projects/p/virtual-machines/web-1\nprojects/p/virtual-machines/web-2"
	if got != want {
		t.Fatalf("quiet output = %q, want %q", got, want)
	}
}

func TestTableSingleRecordKeyValue(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, "table", &computev1.VirtualMachine{Name: "projects/p/virtual-machines/web-1", State: "RUNNING"}); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "name:") || !strings.Contains(got, "state:") {
		t.Fatalf("record view should print key: value lines, got:\n%s", got)
	}
}

func testOrder() *baremetalv1.BareMetalOrder {
	return &baremetalv1.BareMetalOrder{
		Name: "bare-metal-orders/o-1", State: baremetalv1.OrderState_ORDER_STATE_CONFIRMED, MonthlyTotalMinor: 45000, Currency: "USD",
		Lines: []*baremetalv1.BareMetalOrderLine{{SkuDisplayName: "Example One", State: baremetalv1.OrderLineState_ORDER_LINE_STATE_HELD,
			Server: &baremetalv1.BareMetalServerSetup{Name: "bare-metal-instances/web-1"}}},
	}
}

// A resource is a record with its parts below it, not a page that holds only its parts.
func TestResourceRendersItsOwnFieldsAndItsParts(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, "table", testOrder()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bare-metal-orders/o-1", "CONFIRMED", "$450.00", "LINES:", "SERVER", "web-1", "HELD"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("missing %q:\n%s", want, buf.String())
		}
	}
	buf.Reset()
	if err := Write(&buf, "name", testOrder()); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "bare-metal-orders/o-1\n" {
		t.Fatalf("name output %q", buf.String())
	}
}

func TestTimesSayWhichSideOfNowTheyAreOn(t *testing.T) {
	for _, tc := range []struct {
		offset time.Duration
		want   string
	}{
		{-3*time.Hour - time.Minute, "3h ago"},
		{3*time.Hour + time.Minute, "in 3h"},
		{30 * time.Second, "0s ago"}, // two clocks that differ, not a deadline
	} {
		if got := When(time.Now().Add(tc.offset).Unix()); got != tc.want {
			t.Errorf("%v from now: %q, want %q", tc.offset, got, tc.want)
		}
	}
	if got := When(0); got != "-" {
		t.Errorf("no time: %q", got)
	}
	// Any *_unix time, whatever the word before it.
	var buf bytes.Buffer
	quote := &baremetalv1.BareMetalQuote{Name: "bare-metal-quotes/q-1", ValidUntilUnix: time.Now().Add(49 * time.Hour).Unix()}
	if err := Write(&buf, "table", &baremetalv1.ListBareMetalQuotesResponse{Quotes: []*baremetalv1.BareMetalQuote{quote}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "in 2d") {
		t.Fatalf("quote list:\n%s", buf.String())
	}
	// An AGE column says it in its header.
	buf.Reset()
	key := &computev1.SSHKey{Name: "projects/p/ssh-keys/k", CreateTimeUnix: time.Now().Add(-49 * time.Hour).Unix()}
	if err := Write(&buf, "table", &computev1.ListSSHKeysResponse{SshKeys: []*computev1.SSHKey{key}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "AGE") || !strings.HasSuffix(buf.String(), " 2d\n") {
		t.Fatalf("key list:\n%s", buf.String())
	}
}

// Contracts without a server, such as cancelled ones, are told apart by their own names.
func TestContractListNamesTheContract(t *testing.T) {
	var buf bytes.Buffer
	contracts := []*baremetalv1.BareMetalCommitment{
		{Name: "bare-metal-commitments/c-1", LeaseName: "bare-metal-instances/web-1", State: baremetalv1.CommitmentState_COMMITMENT_STATE_ACTIVE},
		{Name: "bare-metal-commitments/c-2", State: baremetalv1.CommitmentState_COMMITMENT_STATE_CANCELLED}}
	if err := Write(&buf, "table", &baremetalv1.ListBareMetalCommitmentsResponse{Commitments: contracts}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(buf.String(), "\n")
	if !strings.HasPrefix(lines[0], "NAME ") || !strings.HasPrefix(lines[1], "c-1 ") || !strings.HasPrefix(lines[2], "c-2 ") || !strings.Contains(lines[2], "CANCELLED") {
		t.Fatalf("contract list:\n%s", buf.String())
	}
	buf.Reset()
	if err := Write(&buf, "table", &baremetalv1.ListBareMetalCommitmentsResponse{}); err != nil || buf.String() != "No contracts found.\n" {
		t.Fatalf("an empty list: %q, %v", buf.String(), err)
	}
}

// Every command that takes an ISO takes its object key, so the list has to show it.
func TestISOListShowsTheObjectKey(t *testing.T) {
	isos := &baremetalv1.ListBareMetalISOsResponse{MaxIsos: 5, Isos: []*baremetalv1.ISOFile{
		{ObjectKey: "baremetal-isos/orgs/acme/one.iso", Filename: "one.iso", Status: "READY", UploadedAtUnix: time.Now().Add(-2 * time.Hour).Unix()},
		{ObjectKey: "baremetal-isos/orgs/acme/two.iso", Filename: "two.iso", Status: "FAILED", ErrorMessage: "404 Not Found"},
	}}
	var names, none, buf bytes.Buffer
	if err := Write(&names, "name", isos); err != nil || names.String() != "baremetal-isos/orgs/acme/one.iso\nbaremetal-isos/orgs/acme/two.iso\n" {
		t.Fatalf("names %q, %v", names.String(), err)
	}
	if err := Write(&none, "table", &baremetalv1.ListBareMetalISOsResponse{MaxIsos: 5}); err != nil || none.String() != "No ISOs found.\n" {
		t.Fatalf("an empty list: %q, %v", none.String(), err)
	}
	if err := Write(&buf, "table", isos); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(buf.String(), "\n")
	for i, want := range []string{"OBJECT_KEY STATUS UPLOADED ERROR_MESSAGE", "baremetal-isos/orgs/acme/one.iso READY 2h ago", "baremetal-isos/orgs/acme/two.iso FAILED - 404 Not Found"} {
		if got := strings.Join(strings.Fields(lines[i]), " "); got != want {
			t.Fatalf("line %d is %q, want %q", i, got, want)
		}
	}
}

// A name in listColumns that the message does not have would silently drop its column.
func TestListColumnsExist(t *testing.T) {
	for full, names := range listColumns {
		found, err := protoregistry.GlobalTypes.FindMessageByName(full)
		if err != nil {
			t.Errorf("%s: %v", full, err)
			continue
		}
		for _, name := range names {
			if _, ok := columnAt(found.Descriptor(), name); !ok {
				t.Errorf("%s has no field for a cell called %q", full, name)
			}
		}
	}
}

func TestPairsAlign(t *testing.T) {
	var buf bytes.Buffer
	if err := WritePairs(&buf, [][2]string{{"Longest label", "a"}, {"Short", "b"}}); err != nil {
		t.Fatal(err)
	}
	if want := "Longest label:  a\nShort:          b\n"; buf.String() != want {
		t.Fatalf("got\n%swant\n%s", buf.String(), want)
	}
}
