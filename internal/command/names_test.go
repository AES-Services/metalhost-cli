package command

import (
	"strings"
	"testing"
)

const vpcList = `{"vpcs":[{"name":"projects/p/vpcs/1","displayName":"web","version":"4"},{"name":"projects/p/vpcs/2","displayName":"twin"},{"name":"projects/p/vpcs/3","displayName":"twin"},{"name":"projects/p/vpcs/twin-id","displayName":"1"}]}`

// What a table shows, an ID or a display name, names the resource in the next command.
func TestNamesAsTablesShowThem(t *testing.T) {
	for _, tc := range []struct {
		typed, sent string
		code        int
		says        []string
	}{
		{"projects/p/vpcs/9", "projects/p/vpcs/9", 0, nil},
		{"2", "projects/p/vpcs/2", 0, nil},
		{"1", "projects/p/vpcs/1", 0, nil}, // another VPC is called "1", but the ID wins
		{"web", "projects/p/vpcs/1", 0, []string{"web is projects/p/vpcs/1"}},
		{"twin", "", exitInvalid, []string{`2 VPCs are called "twin"`, "projects/p/vpcs/2\n  projects/p/vpcs/3"}},
		{"none", "", exitNotFound, []string{`no VPC "none" in projects/p`, "`metalhost vpc list`"}},
	} {
		t.Run(tc.typed, func(t *testing.T) {
			for _, command := range [][]string{{"vpc", "get"}, {"get", "vpc"}, {"describe", "vpc"}, {"vpc", "get", "--name"}} {
				api := newFakeAPI(t, map[string][]string{"ListVpcs": {vpcList}, "GetVpc": {`{"vpc":{"name":"x"}}`}})
				got := api.run(t, append(command, tc.typed)...)
				if got.code != tc.code {
					t.Fatalf("%v: code %d:\n%s", command, got.code, got.stderr)
				}
				requireText(t, "stderr", got.stderr, tc.says...)
				if tc.sent != "" {
					requireText(t, "the request", api.only(t, "GetVpc").body, `"`+tc.sent+`"`)
				} else if len(api.sent("GetVpc")) != 0 {
					t.Fatal("something was requested")
				}
			}
		})
	}
}

// A name is looked up on every page, and a subnet in every VPC.
func TestNameOnALaterPage(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{
		"ListVpcs":       {`{"vpcs":[{"name":"projects/p/vpcs/1"}],"nextPageToken":"more"}`, `{"vpcs":[{"name":"projects/p/vpcs/2"}]}`},
		"ListVpcSubnets": {`{}`, `{"subnets":[{"name":"projects/p/vpcs/2/subnets/7","displayName":"front"}]}`},
		"GetVpcSubnet":   {`{"subnet":{"name":"x"}}`},
	})
	if got := api.run(t, "vpc", "subnet", "get", "front"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "GetVpcSubnet").body, `"projects/p/vpcs/2/subnets/7"`)
}

// The organization of a project can be unknown. The API then looks in all those of the caller.
func TestAProjectWithoutItsOrganization(t *testing.T) {
	for typed, want := range map[string]string{"web": "projects/web", "projects/web": "projects/web", "organizations/acme/projects/web": "organizations/acme/projects/web"} {
		api := newFakeAPI(t, map[string][]string{"ListDisks": {`{}`}})
		if got := api.run(t, "disk", "list", "--project", typed); got.code != 0 {
			t.Fatal(got.stderr)
		}
		requireText(t, typed, api.only(t, "ListDisks").body, `"projectName":"`+want+`"`)
	}
}

// A name of another kind is refused before anything is sent.
func TestANameOfAnotherKind(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetDisk": {`{}`}, "DeleteDisk": {`{}`}})
	for _, args := range [][]string{{"disk", "get", "virtual-machines/1"}, {"disk", "delete", "virtual-machines/1", "--yes"}} {
		got := api.run(t, args...)
		if got.code != exitInvalid || len(api.calls) != 0 {
			t.Fatalf("%v: code %d, calls %+v:\n%s", args, got.code, api.calls, got.stderr)
		}
		requireText(t, "stderr", got.stderr, `"virtual-machines/1" is no name of the form`)
	}
}

func TestLabelsAreChecked(t *testing.T) {
	for _, args := range [][]string{
		{"disk", "create", "--size-gib", "10", "--label", "team"},
		{"disk", "create", "--size-gib", "10", "--label", "=x"},
	} {
		api := newFakeAPI(t, nil)
		if got := api.run(t, args...); got.code != exitInvalid || len(api.calls) != 0 {
			t.Errorf("%v: code %d, calls %+v", args, got.code, api.calls)
		}
	}
}

func TestDeleteRunsTheCommandOfTheKind(t *testing.T) {
	root := NewRootCommand()
	for _, kind := range resourceKinds() {
		path := deleteCommands[kind]
		if kind == "baremetal" {
			continue
		}
		cmd, rest, err := root.Find(strings.Fields(path))
		if err != nil || path == "" || len(rest) != 0 || commandKey(cmd) != path {
			t.Errorf("%s: %q is %v, %v", kind, path, rest, err)
			continue
		}
		if cmd.Flags().Lookup("yes") == nil {
			t.Errorf("%s: `%s` has no --yes", kind, path)
		}
	}
	got := runCLI(t, "", "delete", "baremetal", "x")
	if got.code != exitInvalid {
		t.Errorf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "metalhost baremetal contract end", "metalhost baremetal release")
}

func TestDeleteSaysWhatHappens(t *testing.T) {
	share := `{"fileShares":[{"name":"projects/other/file-shares/1","displayName":"data"}]}`
	t.Run("in another project", func(t *testing.T) {
		api := newFakeAPI(t, map[string][]string{"ListFileShares": {share}, "DeleteFileShare": {`{}`}})
		got := api.run(t, "delete", "file-share", "projects/other/file-shares/1", "--yes")
		if got.code != 0 || got.stdout != "Deleted file share projects/other/file-shares/1\n" {
			t.Fatalf("code %d:\n%s%s", got.code, got.stdout, got.stderr)
		}
		requireText(t, "the list", api.sent("ListFileShares")[0].body, `"projectName":"projects/other"`)
	})
	t.Run("for a script", func(t *testing.T) {
		for format, want := range map[string]string{"json": "{}\n", "name": "projects/other/file-shares/1\n"} {
			api := newFakeAPI(t, map[string][]string{"ListFileShares": {share}, "DeleteFileShare": {`{}`}})
			if got := api.run(t, "file-share", "delete", "projects/other/file-shares/1", "--yes", "-o", format); got.stdout != want {
				t.Errorf("%s: %q", format, got.stdout)
			}
		}
	})
	// The API answers this like a share that was deleted.
	t.Run("missing", func(t *testing.T) {
		for _, name := range []string{"dato", "projects/other/file-shares/2"} {
			api := newFakeAPI(t, map[string][]string{"ListFileShares": {share}, "DeleteFileShare": {`{}`}})
			got := api.run(t, "delete", "file-share", name, "--yes")
			if got.code != exitNotFound || len(api.sent("DeleteFileShare")) != 0 {
				t.Errorf("%s: code %d, calls %+v", name, got.code, api.calls)
			}
		}
	})
	t.Run("VM keeps its disks", func(t *testing.T) {
		asTerminal(t, true)
		api := newFakeAPI(t, map[string][]string{
			"GetVirtualMachine":    {`{"virtualMachine":{"name":"virtual-machines/1","projectName":"projects/p","bootDisk":"projects/p/disks/1"}}`},
			"ListDisks":            {`{"disks":[{"name":"projects/p/disks/1","displayName":"root","sizeGib":10,"attachedVm":"virtual-machines/1"}]}`},
			"DeleteVirtualMachine": {`{}`},
		})
		api.stdin = "n\n"
		got := api.run(t, "delete", "vm", "virtual-machines/1")
		if got.code == 0 || len(api.sent("DeleteVirtualMachine")) != 0 {
			t.Fatalf("code %d, calls %+v", got.code, api.calls)
		}
		requireText(t, "stderr", got.stderr, "These disks are kept, and they are still billed", "root, 10 GiB")

		got = api.run(t, "delete", "vm", "virtual-machines/1", "--yes", "--delete-disks")
		if sent := api.sent("DeleteVirtualMachine"); got.code != 0 || len(sent) != 1 || !strings.Contains(sent[0].body, `"deleteAttachedDisks":true`) {
			t.Fatalf("code %d, sent %v\n%s", got.code, sent, got.stderr)
		}
	})
	t.Run("disks of something else", func(t *testing.T) {
		api := newFakeAPI(t, map[string][]string{"ListVpcs": {`{"vpcs":[{"name":"projects/p/vpcs/1","displayName":"web"}]}`}})
		if got := api.run(t, "delete", "vpc", "web", "--yes", "--delete-disks"); got.code != exitInvalid || len(api.sent("DeleteVpc")) != 0 {
			t.Fatalf("code %d, calls %+v", got.code, api.calls)
		}
	})
}

// --region leaves the rest of a list out, and reads all of it for that.
func TestRegionNarrowsAList(t *testing.T) {
	pages := []string{
		`{"disks":[{"name":"projects/p/disks/1","datacenterName":"datacenters/a"}],"nextPageToken":"more"}`,
		`{"disks":[{"name":"projects/p/disks/2","datacenterName":"datacenters/d"}]}`,
	}
	run := func(t *testing.T, args ...string) (string, *fakeAPI) {
		api := newFakeAPI(t, map[string][]string{"ListDisks": pages})
		t.Setenv("METALHOST_REGION", "datacenters/d") // the usual datacenter does not narrow a list
		got := runCLI(t, "", append([]string{"--endpoint", api.url, "--project", "projects/p", "-q"}, args...)...)
		if got.code != 0 {
			t.Fatal(got.stderr)
		}
		return got.stdout, api
	}
	for _, list := range [][]string{{"disk", "list"}, {"get", "disk"}} {
		if got, api := run(t, append(list, "--region", "d")...); got != "projects/p/disks/2\n" || len(api.calls) != 2 {
			t.Errorf("%v --region: %q, %d calls", list, got, len(api.calls))
		}
		if got, api := run(t, list...); got != "projects/p/disks/1\n" || len(api.calls) != 1 {
			t.Errorf("%v: %q, %d calls", list, got, len(api.calls))
		}
		if got, api := run(t, append(list, "--region", "d", "--limit", "1")...); got != "" || len(api.calls) != 1 {
			t.Errorf("%v --limit: %q, %d calls", list, got, len(api.calls))
		}
	}
	api := newFakeAPI(t, map[string][]string{"ListDisks": pages})
	requireText(t, "stderr", api.run(t, "disk", "list", "--region", "nowhere").stderr, "There are 2, but none in datacenters/nowhere")
	api = newFakeAPI(t, map[string][]string{"ListBareMetalSkus": {`{}`}})
	if got := runCLI(t, "", "--endpoint", api.url, "baremetal", "catalog", "list", "--region", "d"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "ListBareMetalSkus").body, `"datacenterName":"datacenters/d"`)
}

func TestCompletionOfNames(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"vpc", "get", ""}, "web\t1\n2\ttwin\n3\ttwin\n1\ttwin-id\n:4\n"},
		{[]string{"get", "vpc", "we"}, "web\t1\n:4\n"},
		{[]string{"vpc", "delete", "tw"}, "twin-id\t1\n:4\n"},
		{[]string{"vpc", "get", "projects/p/vpcs/2"}, "projects/p/vpcs/2\ttwin\n:4\n"},
		{[]string{"vpc", "get", "web", ""}, ":4\n"},
		{[]string{"vpc", "subnet", "create", "web", "--vpc", "w"}, "web\t1\n:4\n"},
		{[]string{"vm", "create", "--install-iso", ""}, "installer.iso\nother.iso\n:4\n"},
		{[]string{"vm", "create", "--install-iso", "baremetal-isos/orgs/acme/i"}, testISO + "\n:4\n"},
		{[]string{"baremetal", "iso", "delete", "--object-key", "inst"}, "installer.iso\n:4\n"},
		{[]string{"vm", "eject-iso", "w"}, "web-1\t1\n:4\n"},
	} {
		api := newFakeAPI(t, map[string][]string{"ListVpcs": {vpcList}, "ListBareMetalISOs": {isoList}, "ListVirtualMachines": {`{"virtualMachines":[{"name":"virtual-machines/1","hostname":"web-1"}]}`}})
		got := runCLI(t, "", append([]string{"__complete", "--endpoint", api.url, "--project", "projects/p"}, tc.args...)...)
		if got.code != 0 || got.stdout != tc.want {
			t.Errorf("%q: code %d, %q", tc.args, got.code, got.stdout)
		}
	}
}

// A project given to the command itself is where its names are looked for.
func TestCompletionInTheProjectOfTheCommand(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"ListBareMetalISOs": {isoList}})
	got := runCLI(t, "", "__complete", "--endpoint", api.url, "vm", "create", "--project", "organizations/acme/projects/other", "--install-iso", "inst")
	if got.code != 0 || got.stdout != "installer.iso\n:4\n" {
		t.Fatalf("code %d, %q", got.code, got.stdout)
	}
	requireText(t, "the request", api.only(t, "ListBareMetalISOs").body, `"projectName":"organizations/acme/projects/other"`)
}

func TestVersionAsJSON(t *testing.T) {
	got := runCLI(t, "", "version", "-o", "json")
	requireText(t, "stdout", got.stdout, `"version": `, `"commit": `)
}

func TestWrongUsageExits2(t *testing.T) {
	for _, args := range [][]string{{"vmm"}, {"vm", "stopp"}, {"vm", "list", "x"}, {"vm", "list", "--al"}, {"vm", "list", "--limit", "x"}, {"vm", "resize", "virtual-machines/1", "--vcpus"}} {
		if got := runCLI(t, "", args...); got.code != exitInvalid || got.stdout != "" {
			t.Errorf("%v: code %d, stdout %q", args, got.code, got.stdout)
		}
	}
}
