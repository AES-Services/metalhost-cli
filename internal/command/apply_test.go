package command

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	storagev1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/storage/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/storage/v1/storagev1connect"
)

// applyAPI has one disk and one backup schedule, and records what it is asked.
type applyAPI struct {
	storagev1connect.UnimplementedStorageServiceHandler
	disk     *storagev1.Disk
	schedule *storagev1.SnapshotSchedule
	fail     error

	calls     int
	keys      []string
	newDisk   *storagev1.CreateDiskRequest
	newPlan   *storagev1.CreateSnapshotScheduleRequest
	diskEdit  *storagev1.UpdateDiskRequest
	planEdit  *storagev1.UpdateSnapshotScheduleRequest
	planPages []string
}

func (a *applyAPI) GetDisk(_ context.Context, r *connect.Request[storagev1.GetDiskRequest]) (*connect.Response[storagev1.GetDiskResponse], error) {
	a.calls++
	if r.Msg.GetName() != a.disk.GetName() {
		return nil, connect.NewError(connect.CodeNotFound, nil)
	}
	return connect.NewResponse(&storagev1.GetDiskResponse{Disk: a.disk}), nil
}

func (a *applyAPI) CreateDisk(_ context.Context, r *connect.Request[storagev1.CreateDiskRequest]) (*connect.Response[storagev1.CreateDiskResponse], error) {
	a.calls++
	a.newDisk, a.keys = r.Msg, append(a.keys, r.Header().Get("Idempotency-Key"))
	if a.fail != nil {
		return nil, a.fail
	}
	return connect.NewResponse(&storagev1.CreateDiskResponse{Disk: &storagev1.Disk{Name: r.Msg.GetParent() + "/disks/new"}}), nil
}

func (a *applyAPI) UpdateDisk(_ context.Context, r *connect.Request[storagev1.UpdateDiskRequest]) (*connect.Response[storagev1.UpdateDiskResponse], error) {
	a.calls++
	a.diskEdit = r.Msg
	if a.fail != nil {
		return nil, a.fail
	}
	return connect.NewResponse(&storagev1.UpdateDiskResponse{Disk: a.disk}), nil
}

// ListSnapshotSchedules has the schedule on the second page.
func (a *applyAPI) ListSnapshotSchedules(_ context.Context, r *connect.Request[storagev1.ListSnapshotSchedulesRequest]) (*connect.Response[storagev1.ListSnapshotSchedulesResponse], error) {
	a.calls++
	a.planPages = append(a.planPages, r.Msg.GetProjectName())
	if r.Msg.GetPageToken() == "" {
		return connect.NewResponse(&storagev1.ListSnapshotSchedulesResponse{NextPageToken: "2"}), nil
	}
	return connect.NewResponse(&storagev1.ListSnapshotSchedulesResponse{Schedules: []*storagev1.SnapshotSchedule{a.schedule}}), nil
}

func (a *applyAPI) CreateSnapshotSchedule(_ context.Context, r *connect.Request[storagev1.CreateSnapshotScheduleRequest]) (*connect.Response[storagev1.CreateSnapshotScheduleResponse], error) {
	a.calls++
	a.newPlan, a.keys = r.Msg, append(a.keys, r.Header().Get("Idempotency-Key"))
	return connect.NewResponse(&storagev1.CreateSnapshotScheduleResponse{Schedule: r.Msg.GetSchedule()}), nil
}

func (a *applyAPI) UpdateSnapshotSchedule(_ context.Context, r *connect.Request[storagev1.UpdateSnapshotScheduleRequest]) (*connect.Response[storagev1.UpdateSnapshotScheduleResponse], error) {
	a.calls++
	a.planEdit = r.Msg
	return connect.NewResponse(&storagev1.UpdateSnapshotScheduleResponse{Schedule: a.schedule}), nil
}

func newApplyAPI(t *testing.T) *applyAPI {
	t.Helper()
	isolatedMonitoringCLI(t)
	api := &applyAPI{
		disk: &storagev1.Disk{
			Name: "projects/p/disks/data", ProjectName: "projects/p", DisplayName: "Data", DatacenterName: "datacenters/d",
			SizeGib: 50, StorageClass: "nvme", Labels: map[string]string{"team": "a"}, State: "AVAILABLE", CreateTimeUnix: 1700000000,
		},
		schedule: &storagev1.SnapshotSchedule{
			Name: "projects/p/snapshot-schedules/s1", ProjectName: "projects/p", Target: "projects/p", DisplayName: "Nightly",
			Cadence: "DAILY", HourUtc: 3, RetentionCount: 7, Enabled: true, NextRunAtUnix: 1700000000,
		},
	}
	mux := http.NewServeMux()
	mux.Handle(storagev1connect.NewStorageServiceHandler(api))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("METALHOST_ENDPOINT", server.URL)
	t.Setenv("METALHOST_API_KEY", "test-key")
	return api
}

func requireCode(t *testing.T, got cliResult, want int) {
	t.Helper()
	if got.code != want {
		t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", got.code, want, got.stdout, got.stderr)
	}
}

func TestApplySendsOnlyWhatIsDifferent(t *testing.T) {
	api := newApplyAPI(t)
	got := runCLI(t, "kind: Disk\nspec:\n  name: projects/p/disks/data\n  displayName: Renamed\n  sizeGib: 50\n  labels: {team: a}\n", "apply", "-f", "-")
	requireCode(t, got, 0)
	want := &storagev1.Disk{Name: "projects/p/disks/data", DisplayName: "Renamed"}
	if paths := api.diskEdit.GetUpdateMask().GetPaths(); !slices.Equal(paths, []string{"display_name"}) || !proto.Equal(api.diskEdit.GetDisk(), want) {
		t.Fatalf("sent %v", api.diskEdit)
	}
}

func TestApplyClearsWhatTheFileGivesEmpty(t *testing.T) {
	api := newApplyAPI(t)
	requireCode(t, runCLI(t, "name: projects/p/disks/data\nlabels: {}\ndisplay_name: ''\n", "apply", "--kind", "disk", "-f", "-"), 0)
	if paths := api.diskEdit.GetUpdateMask().GetPaths(); !slices.Equal(paths, []string{"display_name", "labels"}) {
		t.Fatalf("disk mask %v", paths)
	}
	requireCode(t, runCLI(t, "name: projects/p/snapshot-schedules/s1\nenabled: false\n", "apply", "--kind", "backup-schedule", "-f", "-"), 0)
	if paths := api.planEdit.GetUpdateMask().GetPaths(); !slices.Equal(paths, []string{"enabled"}) || api.planEdit.GetSchedule().GetEnabled() {
		t.Fatalf("schedule sent %v", api.planEdit)
	}
}

func TestApplyOfASavedFileChangesNothing(t *testing.T) {
	api := newApplyAPI(t)
	for _, save := range [][]string{{"get", "disk", "projects/p/disks/data", "-o", "yaml"}, {"get", "disk", "projects/p/disks/data", "-o", "json"}} {
		saved := runCLI(t, "", save...)
		requireCode(t, saved, 0)
		got := runCLI(t, saved.stdout, "apply", "--kind", "disk", "-f", "-")
		requireCode(t, got, 0)
		requireText(t, "stderr", got.stderr, "Nothing to change: projects/p/disks/data is as the file says.")
		requireText(t, "stdout", got.stdout, "projects/p/disks/data")
	}
	if api.diskEdit != nil {
		t.Fatalf("sent %v", api.diskEdit)
	}
}

func TestApplyIgnoresAnOlderState(t *testing.T) {
	api := newApplyAPI(t)
	got := runCLI(t, "name: projects/p/disks/data\nstate: CREATING\ncreateTimeUnix: '5'\ndisplayName: New\n", "apply", "--kind", "disk", "-f", "-")
	requireCode(t, got, 0)
	requireText(t, "stderr", got.stderr, "Not taken from the file, because Metalhost sets it: createTimeUnix, state.")
	if paths := api.diskEdit.GetUpdateMask().GetPaths(); !slices.Equal(paths, []string{"display_name"}) {
		t.Fatalf("mask %v", paths)
	}
}

func TestApplyRefusesAChangeItCannotMake(t *testing.T) {
	api := newApplyAPI(t)
	got := runCLI(t, "name: projects/p/disks/data\nsizeGib: 80\nstorageClass: hdd\ndisplayName: New\n", "apply", "--kind", "disk", "-f", "-")
	requireCode(t, got, exitInvalid)
	requireText(t, "stderr", got.stderr, "nothing was changed", "sizeGib (use `metalhost disk resize`), storageClass")
	got = runCLI(t, "name: projects/p/snapshot-schedules/s1\ntarget: projects/p/disks/data\n", "apply", "--kind", "backup-schedule", "-f", "-")
	requireCode(t, got, exitInvalid)
	requireText(t, "stderr", got.stderr, "cannot change target of a backup-schedule")
	if api.diskEdit != nil || api.planEdit != nil {
		t.Fatal("an update was sent")
	}
}

func TestApplyFindsAScheduleOnALaterPage(t *testing.T) {
	api := newApplyAPI(t)
	requireCode(t, runCLI(t, "kind: SnapshotSchedule\nspec: {name: projects/p/snapshot-schedules/s1, retentionCount: 14}\n", "apply", "-f", "-"), 0)
	if !slices.Equal(api.planPages, []string{"projects/p", "projects/p"}) || api.planEdit.GetSchedule().GetRetentionCount() != 14 {
		t.Fatalf("pages of %v, sent %v", api.planPages, api.planEdit)
	}
}

func TestApplyOfAMissingResourceFails(t *testing.T) {
	newApplyAPI(t)
	for kind, name := range map[string]string{"disk": "projects/p/disks/gone", "backup-schedule": "projects/p/snapshot-schedules/gone"} {
		got := runCLI(t, "name: "+name+"\ndisplayName: x\n", "apply", "--kind", kind, "-f", "-")
		requireCode(t, got, exitNotFound)
		requireText(t, "stderr", got.stderr, "there is no "+kind+" "+name)
	}
}

func TestApplySaysWhenAnUpdateMayHaveBeenMade(t *testing.T) {
	api := newApplyAPI(t)
	api.fail = connect.NewError(connect.CodeUnavailable, nil)
	got := runCLI(t, "name: projects/p/disks/data\ndisplayName: x\n", "apply", "--kind", "disk", "-f", "-")
	requireCode(t, got, exitUnavailable)
	requireText(t, "stderr", got.stderr, "we do not know whether displayName of projects/p/disks/data was changed", "metalhost get disk projects/p/disks/data")
}

func TestApplyRefusesAFileItWouldNotFullyFollow(t *testing.T) {
	api := newApplyAPI(t)
	for name, tc := range map[string]struct {
		file, want string
		args       []string
	}{
		"two documents":       {file: "kind: Disk\nspec: {sizeGib: 1}\n---\nkind: Disk\nspec: {sizeGib: 2}\n", want: "the file has 2 documents, and nothing was sent"},
		"unknown field":       {file: "kind: Disk\nspec: {sizeGb: 1}\n", want: `a disk has no field "sizeGb"`},
		"field beside spec":   {file: "kind: Disk\nsizeGib: 9\nspec: {displayName: x}\n", want: `"sizeGib" is not known beside "spec"`},
		"field in both cases": {file: "kind: Disk\nspec: {sizeGib: 1, size_gib: 2}\n", want: "the file has sizeGib twice"},
		"wrong value":         {file: "kind: Disk\nspec: {sizeGib: big}\n", want: "the value of sizeGib does not fit; want a whole number"},
		"label not text":      {file: "kind: Disk\nspec: {labels: {v: 1.10}}\n", want: "the value of labels does not fit; want names with text values"},
		"yes as a switch":     {file: "kind: SnapshotSchedule\nspec: {enabled: 'yes'}\n", want: "the value of enabled does not fit; want true or false"},
		"no kind":             {file: "spec: {sizeGib: 1}\n", want: `the file has no "kind"`},
		"no spec":             {file: "kind: Disk\nsizeGib: 1\n", want: "pass --kind disk"},
		"empty":               {file: "---\n", want: "the file is empty"},
		"not YAML":            {file: "kind: [", want: "not valid YAML or JSON"},
		"VM":                  {file: "kind: VirtualMachine\nspec: {name: x}\n", want: "metalhost vm apply -f FILE"},
		"other kind":          {file: "kind: Vpc\nspec: {name: x}\n", want: "It takes Disk and SnapshotSchedule"},
		"two kinds":           {file: "kind: Disk\nspec: {sizeGib: 1}\n", args: []string{"--kind", "backup-schedule"}, want: "--kind says backup-schedule, and the file says Disk"},
		"two parents":         {file: "kind: Disk\nparent: projects/a\nspec: {sizeGib: 1}\n", args: []string{"--parent", "projects/b"}, want: "--parent says projects/b, and the file says projects/a"},
		"two organizations":   {file: "sizeGib: 1\nprojectName: organizations/a/projects/x\n", args: []string{"--kind", "disk", "--parent", "organizations/b/projects/x"}, want: "the project is given twice"},
		"two projects":        {file: "sizeGib: 1\nprojectName: projects/a\n", args: []string{"--kind", "disk", "--parent", "projects/b"}, want: "the project is given twice"},
		"parent of another":   {file: "name: projects/p/disks/data\n", args: []string{"--kind", "disk", "--parent", "projects/b"}, want: "projects/p/disks/data is not in projects/b"},
		"name of another":     {file: "name: projects/p/vms/data\n", args: []string{"--kind", "disk"}, want: "is not the name of a disk"},
		"key for an update":   {file: "name: projects/p/disks/data\n", args: []string{"--kind", "disk", "--idempotency-key", "k"}, want: "--idempotency-key is for a new disk"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runCLI(t, tc.file, append([]string{"apply", "-f", "-"}, tc.args...)...)
			requireCode(t, got, exitInvalid)
			requireText(t, "stderr", got.stderr, tc.want)
		})
	}
	if api.calls != 0 {
		t.Fatalf("%d requests were sent", api.calls)
	}
}

func TestApplyCreatesInTheGivenProject(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		args []string
	}{
		"parent in the file":              {file: "kind: Disk\nparent: projects/a\nspec: {sizeGib: 5}\n"},
		"parent in the file, with --kind": {file: "kind: Disk\nparent: projects/a\nspec: {sizeGib: 5}\n", args: []string{"--kind", "disk"}},
		"--parent with an envelope":       {file: "kind: disks\nspec: {sizeGib: 5}\n", args: []string{"--parent", "projects/a"}},
		"--parent with bare fields":       {file: "sizeGib: 5\n", args: []string{"--kind", "Disk", "--parent", "projects/a"}},
		"projectName":                     {file: "sizeGib: 5\nprojectName: projects/a\n", args: []string{"--kind", "disk"}},
		"--project":                       {file: "sizeGib: 5\n", args: []string{"--kind", "disk", "--project", "projects/a"}},
	} {
		t.Run(name, func(t *testing.T) {
			api := newApplyAPI(t)
			t.Setenv("METALHOST_PROJECT", "projects/of-the-profile")
			got := runCLI(t, tc.file, append([]string{"apply", "-f", "-"}, tc.args...)...)
			requireCode(t, got, 0)
			requireText(t, "stdout", got.stdout, "projects/a/disks/new")
			if api.newDisk.GetParent() != "projects/a" || api.newDisk.GetDisk().GetSizeGib() != 5 {
				t.Fatalf("sent %v", api.newDisk)
			}
		})
	}
}

func TestApplyCreateCanBeRetried(t *testing.T) {
	api := newApplyAPI(t)
	api.fail = connect.NewError(connect.CodeUnavailable, nil)
	file := "kind: Disk\nparent: projects/p\nspec: {sizeGib: 5}\n"
	got := runCLI(t, file, "apply", "-f", "-")
	requireCode(t, got, exitUnavailable)
	requireText(t, "stderr", got.stderr, "we do not know whether the disk was created")
	if api.keys[0] == "" || strings.Count(got.stderr, "--idempotency-key "+api.keys[0]) != 2 {
		t.Fatalf("key %q, stderr:\n%s", api.keys[0], got.stderr)
	}
	api.fail = nil
	requireCode(t, runCLI(t, file, "apply", "-f", "-", "--idempotency-key", api.keys[0]), 0)
	if api.keys[1] != api.keys[0] {
		t.Fatalf("keys %q", api.keys)
	}
}

func TestApplyCreatesAScheduleThatRuns(t *testing.T) {
	api := newApplyAPI(t)
	file := "target: projects/p/disks/data\ncadence: DAILY\nretentionCount: 7\nnextRunAtUnix: 5\n"
	requireCode(t, runCLI(t, file, "apply", "--kind", "backup-schedule", "--parent", "projects/p", "-f", "-"), 0)
	if s := api.newPlan.GetSchedule(); !s.GetEnabled() || s.GetProjectName() != "projects/p" || s.GetNextRunAtUnix() != 0 || api.keys[0] == "" {
		t.Fatalf("sent %v with key %q", api.newPlan, api.keys[0])
	}
	requireCode(t, runCLI(t, file+"enabled: false\n", "apply", "--kind", "backup-schedule", "--parent", "projects/p", "-f", "-"), 0)
	if api.newPlan.GetSchedule().GetEnabled() {
		t.Fatal("a schedule with enabled: false was created running")
	}
}

func TestApplyKeepsDatesInLabelsAsWritten(t *testing.T) {
	api := newApplyAPI(t)
	requireCode(t, runCLI(t, "kind: Disk\nparent: projects/p\nspec: {sizeGib: 5, labels: {until: 2027-01-31}}\n", "apply", "-f", "-"), 0)
	if labels := api.newDisk.GetDisk().GetLabels(); !maps.Equal(labels, map[string]string{"until": "2027-01-31"}) {
		t.Fatalf("labels %v", labels)
	}
}

func TestUnwrapSingleResource(t *testing.T) {
	// GetDiskResponse{disk} → bare Disk.
	resp := &storagev1.GetDiskResponse{Disk: &storagev1.Disk{Name: "projects/p/disks/d", DisplayName: "x"}}
	got := unwrapSingleResource(resp)
	if got.ProtoReflect().Descriptor().Name() != "Disk" {
		t.Fatalf("unwrap = %s, want Disk", got.ProtoReflect().Descriptor().Name())
	}

	// A multi-field message is returned unchanged.
	multi := &storagev1.ListDisksResponse{}
	if unwrapSingleResource(multi).ProtoReflect().Descriptor().Name() != "ListDisksResponse" {
		t.Fatal("multi-field message should not be unwrapped")
	}
}
