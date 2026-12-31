package command

import (
	"strings"
	"testing"
	"time"
)

func quickPolls(t *testing.T) {
	t.Helper()
	saved := waitPoll
	waitPoll = time.Millisecond
	t.Cleanup(func() { waitPoll = saved })
}

// These creates are answered while the resource is still being made, and name no operation.
func TestWaitForAResourceWithoutAnOperation(t *testing.T) {
	quickPolls(t)
	for _, tc := range []struct {
		name, create, read string
		args               []string
		making, ready      string
		failed, reason     string
	}{
		{"VM backup", "SnapshotVirtualMachine", "GetVmSnapshot", []string{"vm", "backup", "create", "--vm", "virtual-machines/1", "--display-name", "r"},
			`{"snapshot":{"name":"projects/p/vm-snapshots/1","state":"CREATING"}}`, `{"snapshot":{"name":"projects/p/vm-snapshots/1","state":"READY"}}`,
			`{"snapshot":{"name":"projects/p/vm-snapshots/1","state":"ERROR","errorMessage":"no space"}}`, "its state is ERROR (no space)"},
		{"disk backup", "CreateSnapshot", "GetSnapshot", []string{"disk", "backup", "create", "projects/p/disks/1"},
			`{"snapshot":{"name":"projects/p/snapshots/1","state":"CREATING"}}`, `{"snapshot":{"name":"projects/p/snapshots/1","state":"READY"}}`,
			`{"snapshot":{"name":"projects/p/snapshots/1","state":"ERROR"}}`, "its state is ERROR"},
		{"disk", "CreateDisk", "GetDisk", []string{"disk", "create", "--size-gib", "10"},
			`{"disk":{"name":"projects/p/disks/1","state":"PROVISIONING"}}`, `{"disk":{"name":"projects/p/disks/1","state":"AVAILABLE"}}`,
			`{"disk":{"name":"projects/p/disks/1","state":"ERROR","stateMessage":"The image is not a raw disk."}}`, "its state is ERROR (The image is not a raw disk.)"},
		{"file share", "CreateFileShare", "GetFileShare", []string{"file-share", "create", "--size-gib", "10"},
			`{"fileShare":{"name":"projects/p/file-shares/1","state":"PROVISIONING"}}`, `{"fileShare":{"name":"projects/p/file-shares/1","state":"AVAILABLE"}}`,
			`{"fileShare":{"name":"projects/p/file-shares/1","state":"DELETED"}}`, "its state is DELETED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			field := func(key, answer string) string {
				_, rest, _ := strings.Cut(answer, `"`+key+`":"`)
				value, _, _ := strings.Cut(rest, `"`)
				return value
			}
			state := func(answer string) string { return field("state", answer) }
			name := field("name", tc.making)
			api := newFakeAPI(t, map[string][]string{tc.create: {tc.making}, tc.read: {tc.making, tc.ready}})
			got := api.run(t, append(tc.args, "--wait", "-o", "json")...)
			if got.code != 0 || len(api.sent(tc.read)) != 2 {
				t.Fatalf("code %d, %d reads:\n%s", got.code, len(api.sent(tc.read)), got.stderr)
			}
			requireText(t, "stdout", got.stdout, state(tc.ready))

			api = newFakeAPI(t, map[string][]string{tc.create: {tc.making}})
			got = api.run(t, append(tc.args, "-o", "json")...)
			if got.code != 0 || len(api.sent(tc.read)) != 0 {
				t.Fatalf("without --wait: code %d, calls %+v", got.code, api.calls)
			}
			requireText(t, "stdout", got.stdout, state(tc.making))

			api = newFakeAPI(t, map[string][]string{tc.create: {tc.making}, tc.read: {tc.failed}})
			got = api.run(t, append(tc.args, "--wait", "-o", "json")...)
			if got.code != exitGeneric {
				t.Fatalf("failed: code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "stderr", got.stderr, name+" cannot be used", tc.reason)
			requireText(t, "stdout", got.stdout, state(tc.failed))

			api = newFakeAPI(t, map[string][]string{tc.create: {tc.making}, tc.read: {tc.making}})
			got = api.run(t, append(tc.args, "--wait", "--wait-timeout", "20ms")...)
			if got.code != exitGeneric {
				t.Fatalf("timeout: code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "timed out after 20ms", "is still "+state(tc.making), "Check it with `metalhost ")

			api = newFakeAPI(t, map[string][]string{tc.create: {tc.making}, tc.read: {noAnswer, noAnswer, tc.ready}})
			got = api.run(t, append(tc.args, "--wait")...)
			if got.code != 0 || strings.Count(got.stderr, "The API does not answer") != 1 {
				t.Fatalf("a short outage: code %d:\n%s", got.code, got.stderr)
			}

			api = newFakeAPI(t, map[string][]string{tc.create: {tc.making}, tc.read: {refusal + "permission_denied no"}})
			got = api.run(t, append(tc.args, "--wait")...)
			if got.code != exitPermission {
				t.Fatalf("unreadable: code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "stderr", got.stderr, name+" was created, but its state could not be read")
		})
	}
}
