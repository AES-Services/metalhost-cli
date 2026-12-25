package command

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// shellSplit undoes shellWord.
func shellSplit(line string) (words []string) {
	word, quoted, begun, escaped := "", false, false, false
	for _, r := range line {
		switch {
		case escaped:
			word, escaped = word+string(r), false
		case r == '\\' && !quoted:
			escaped = true
		case r == '\'':
			quoted, begun = !quoted, true
		case r == ' ' && !quoted:
			if begun {
				words = append(words, word)
			}
			word, begun = "", false
		default:
			word, begun = word+string(r), true
		}
	}
	if begun {
		words = append(words, word)
	}
	return words
}

// After a lost answer, the command that the error shows sends exactly the same request, also when
// the change was made and the resource has another name and version by now.
func TestTheRetryCommandSendsTheSameRequest(t *testing.T) {
	const vpc = `{"vpc":{"name":"projects/p/vpcs/1","displayName":"a b","version":"4"}}`
	const nic = `{"interfaces":[{"id":"a","generation":"3","addresses":[{"leaseId":"l1","addressRange":"10.0.0.9/32"}]}]}`
	ownID := []string{"--request-id", "5b84a7cc-93ed-4a00-8f46-9a86a68da846"}
	for name, tc := range map[string]struct {
		method  string
		answers map[string][]string
		later   map[string]string // what the API answers after the change
		args    []string
	}{
		"renamed": {"UpdateVpc", map[string][]string{"ListVpcs": {`{"vpcs":[{"name":"projects/p/vpcs/1","displayName":"a b"}]}`}, "GetVpc": {vpc}},
			map[string]string{"ListVpcs": `{}`, "GetVpc": `{"vpc":{"name":"projects/p/vpcs/1","displayName":"it's","version":"5"}}`},
			[]string{"vpc", "update", "a b", "--display-name", "it's"}},
		"own request ID": {"UpdateVpc", map[string][]string{"GetVpc": {vpc}},
			map[string]string{"GetVpc": `{"vpc":{"name":"projects/p/vpcs/1","displayName":"b","version":"5"}}`},
			append([]string{"vpc", "update", "projects/p/vpcs/1", "--display-name", "b"}, ownID...)},
		"delete KIND": {"DeleteLoadBalancer", map[string][]string{"ListLoadBalancers": {`{"loadBalancers":[{"name":"projects/p/load-balancers/1","displayName":"web"}]}`}, "GetLoadBalancer": {`{"loadBalancer":{"generation":"7"}}`}},
			map[string]string{"ListLoadBalancers": `{}`, "GetLoadBalancer": refusal + "not_found gone"},
			[]string{"delete", "load-balancer", "web", "--yes"}},
		"address of an alias": {"RemoveVmIpv4Alias", map[string][]string{"GetVmNetworkInterfaces": {nic}},
			map[string]string{"GetVmNetworkInterfaces": `{"interfaces":[{"id":"a","generation":"4"}]}`},
			[]string{"vm", "network", "alias", "remove", "virtual-machines/1", "--lease-id", "10.0.0.9"}},
		"a switch and a list": {"UpdateVmInternetPolicy", map[string][]string{"GetVmInternetPolicy": {`{"policy":{"generation":"2","allowIpv6Internet":true}}`}},
			map[string]string{"GetVmInternetPolicy": `{"policy":{"generation":"3"}}`},
			[]string{"vm", "network", "internet-policy", "set", "virtual-machines/1", "--allow-outbound-internet=false"}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.answers[tc.method] = []string{noAnswer}
			api := newFakeAPI(t, tc.answers)
			got := api.run(t, tc.args...)
			if got.code != exitUnavailable {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
			first := api.sent(tc.method)[0].body
			lines := strings.Split(strings.TrimSpace(got.stderr), "\n")
			words := shellSplit(strings.TrimSpace(lines[len(lines)-1]))

			api.answer(tc.method, `{}`)
			for method, answer := range tc.later {
				api.answer(method, answer)
			}
			sent := len(api.sent(tc.method))
			got = runCLI(t, "", words[1:]...)
			if calls := api.sent(tc.method); got.code != 0 || len(calls) != sent+1 || calls[sent].body != first {
				t.Fatalf("%q: code %d\n%s\nfirst  %s\nsecond %+v", words, got.code, got.stderr, first, calls[sent:])
			}
		})
	}
}

// "delete KIND" has always asked, also where the command it runs was released without a question.
func TestDeleteKindNeedsAYes(t *testing.T) {
	for kind, name := range map[string]string{
		"vpc": "projects/p/vpcs/1", "public-ip": "projects/p/public-ips/1", "webhook": "webhook-subscriptions/1", "ssh-key": "projects/p/sshKeys/1",
		"security-group": "projects/p/securityGroups/1", "load-balancer": "projects/p/load-balancers/1", "vm": "virtual-machines/1",
		"disk": "projects/p/disks/1", "file-share": "projects/p/fileShares/1",
	} {
		for _, stdin := range []string{"", "n\n"} {
			api := newFakeAPI(t, map[string][]string{
				"GetVpc": {`{"vpc":{"version":"1"}}`}, "GetPublicIp": {`{"publicIp":{"generation":"1"}}`}, "GetLoadBalancer": {`{"loadBalancer":{"generation":"1"}}`},
				"GetSubscription": {`{"subscription":{"name":"webhook-subscriptions/1"}}`}, "ListSSHKeys": {`{"sshKeys":[{"name":"projects/p/sshKeys/1"}]}`},
				"ListFileShares": {`{"fileShares":[{"name":"projects/p/fileShares/1"}]}`}, "GetVirtualMachine": {`{"virtualMachine":{"name":"virtual-machines/1"}}`},
			})
			api.stdin = stdin
			got := api.run(t, "delete", kind, name)
			for _, call := range api.calls {
				if strings.HasPrefix(call.method, "Delete") || strings.HasPrefix(call.method, "Release") {
					t.Errorf("%s, stdin %q: %s", kind, stdin, call.method)
				}
			}
			if got.code == 0 {
				t.Errorf("%s, stdin %q: code 0", kind, stdin)
			}
			requireText(t, kind, got.stderr, "nothing was changed")
		}
	}
}

// Names belong to the project that the command names, and not to the one in use.
func TestNamesAreLookedUpInTheProjectOfTheCommand(t *testing.T) {
	for _, args := range [][]string{
		{"firewall", "create", "--project", "projects/other", "--vm", "web", "--port", "22/tcp"},
		{"vm", "snapshot", "list", "--project", "projects/other", "--vm", "web"},
	} {
		api := newFakeAPI(t, map[string][]string{"ListVirtualMachines": {`{"virtualMachines":[{"name":"virtual-machines/1","hostname":"web"}]}`}, "CreateFirewallRule": {`{}`}, "ListVmSnapshots": {`{}`}})
		t.Setenv("METALHOST_PROJECT", "projects/p")
		if got := runCLI(t, "", append([]string{"--endpoint", api.url, "--region", "d"}, args...)...); got.code != 0 {
			t.Fatal(got.stderr)
		}
		requireText(t, args[0], api.only(t, "ListVirtualMachines").body, "projects/other")
	}

	api := newFakeAPI(t, map[string][]string{"GetVmInternetPolicy": {`{"policy":{"generation":"2"}}`}, "GetVmNetworkInterfaces": {`{"interfaces":[{"id":"a","generation":"3"}]}`}, "AddVmIpv4Alias": {`{}`}})
	t.Setenv("METALHOST_PROJECT", "projects/p")
	if got := runCLI(t, `{"projectName":"projects/other","targetVm":"virtual-machines/1"}`, "--endpoint", api.url, "vm", "network", "alias", "add", "--file", "-"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the read", api.only(t, "GetVmNetworkInterfaces").body, "projects/other")
}

func TestABackupTargetIsNamedLikeTheVMOrDisk(t *testing.T) {
	vms, disks := `{"virtualMachines":[{"name":"virtual-machines/1","hostname":"web"},{"name":"virtual-machines/2","hostname":"both"}]}`, `{"disks":[{"name":"projects/p/disks/1","displayName":"data"},{"name":"projects/p/disks/2","displayName":"both"}]}`
	create := func(target string) (*fakeAPI, cliResult) {
		api := newFakeAPI(t, map[string][]string{"ListVirtualMachines": {vms}, "ListDisks": {disks}, "CreateSnapshotSchedule": {`{}`}})
		return api, api.run(t, "storage", "backup-schedule", "create", "--target", target)
	}
	for typed, want := range map[string]string{"web": "virtual-machines/1", "data": "projects/p/disks/1", "virtual-machines/9": "virtual-machines/9"} {
		api, got := create(typed)
		if got.code != 0 {
			t.Fatal(got.stderr)
		}
		requireText(t, typed, api.only(t, "CreateSnapshotSchedule").body, `"target":"`+want+`"`)
	}
	for typed, code := range map[string]int{"nothing": exitNotFound, "both": 2} {
		api, got := create(typed)
		if got.code != code || len(api.sent("CreateSnapshotSchedule")) != 0 {
			t.Fatalf("%s: exit %d, %s", typed, got.code, got.stderr)
		}
	}
}

func TestAnAlertRuleIsNamedAsTheTableShowsIt(t *testing.T) {
	rules := `{"rules":[{"id":"11111111-1111-4111-8111-111111111111","version":"4","spec":{"displayName":"CPU high"}},{"id":"2","version":"1","spec":{"displayName":"other"}}]}`
	for _, typed := range []string{"CPU high", "11111111-1111-4111-8111-111111111111"} {
		api := newFakeAPI(t, map[string][]string{"ListAlertRules": {rules}, "DeleteAlertRule": {`{}`}, "ListAlertInstances": {`{}`}})
		got := api.run(t, "monitoring", "rules", "delete", typed, "--yes")
		if got.code != 0 {
			t.Fatal(got.stderr)
		}
		requireText(t, typed, got.stdout, "Deleted alert rule 11111111-1111-4111-8111-111111111111")
		requireText(t, typed, api.only(t, "DeleteAlertRule").body, `"id":"11111111-1111-4111-8111-111111111111"`, `"expectedVersion":"4"`)
		if got := api.run(t, "monitoring", "rules", "instances", typed); got.code != 0 {
			t.Fatal(got.stderr)
		}
		requireText(t, typed, api.only(t, "ListAlertInstances").body, `"ruleId":"11111111-1111-4111-8111-111111111111"`)
	}
}

func TestANewAlertRuleKeepsItsIDWhenItIsSentAgain(t *testing.T) {
	const request = "AAAAAAAA-1111-4111-8111-111111111111" // capitals, as uuidgen writes them on macOS
	send := func(method, body string, args ...string) map[string]any {
		api := newFakeAPI(t, map[string][]string{method: {`{}`}})
		api.stdin = body
		if got := api.run(t, append(args, "--file", "-")...); got.code != 0 {
			t.Fatal(got.stderr)
		}
		var sent map[string]any
		if err := json.Unmarshal([]byte(api.only(t, method).body), &sent); err != nil {
			t.Fatal(err)
		}
		return sent
	}
	rule := func(args ...string) map[string]any {
		return send("SaveAlertRule", `{"spec":{"displayName":"CPU"}}`, append([]string{"monitoring", "rules", "save"}, args...)...)
	}
	first, again, other := rule("--request-id", request), rule("--request-id", request), rule()
	if id, _ := first["id"].(string); !canonicalID.MatchString(id) || id != again["id"] || id == other["id"] || first["requestId"] != strings.ToLower(request) {
		t.Fatalf("%v\n%v\n%v", first, again, other)
	}
	if own := rule(request); own["id"] != strings.ToLower(request) {
		t.Fatal(own)
	}

	destination := func(body string) map[string]any {
		return send("SaveAlertDestination", body, "monitoring", "destinations", "save", "--request-id", request)["destination"].(map[string]any)
	}
	made := destination(`{"destination":{"kind":"SLACK"},"webhookUrl":"https://example.invalid/x"}`)
	if name, _ := made["name"].(string); !strings.HasPrefix(name, "alert-destinations/") || !canonicalID.MatchString(strings.TrimPrefix(name, "alert-destinations/")) || made["projectName"] != "projects/p" {
		t.Fatal(made)
	}
	if kept := destination(`{"destination":{"name":"alert-destinations/1","projectName":"projects/other"}}`); kept["name"] != "alert-destinations/1" || kept["projectName"] != "projects/other" {
		t.Fatal(kept)
	}
}

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestAPublicIPIsNamedByItsAddress(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"ListPublicIps": {`{"publicIps":[{"name":"projects/p/public-ips/1","ipAddress":"203.0.113.7"}]}`}, "GetPublicIp": {`{}`}})
	if got := api.run(t, "public-ip", "get", "203.0.113.7"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "GetPublicIp").body, "projects/p/public-ips/1")

	// The same flag takes addresses here, and an alert destination elsewhere.
	api = newFakeAPI(t, map[string][]string{"CreateFirewallRule": {`{}`}})
	if got := api.run(t, "firewall", "create", "--vm", "virtual-machines/1", "--direction", "egress", "--port", "53/udp", "--destination", "1.1.1.1"); got.code != 0 {
		t.Fatal(got.stderr)
	}
}

// A key can belong to a service account, and a key that was replaced can have the name of the new one.
func TestKeysOfServiceAccountsHaveNames(t *testing.T) {
	accounts := `{"serviceAccounts":[{"name":"projects/p/serviceAccounts/1"}]}`
	own := `{"credentials":[{"name":"automation-credentials/aa","displayName":"ci","revokedAtUnix":"5"},{"name":"automation-credentials/bb","displayName":"ci"}]}`
	api := newFakeAPI(t, map[string][]string{"ListServiceAccounts": {accounts}, "ListCredentials": {own, `{"credentials":[{"name":"automation-credentials/cc","displayName":"deploy"}]}`}, "RevokeCredential": {`{}`}})
	if got := api.run(t, "automation", "keys", "revoke", "deploy"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "RevokeCredential").body, "automation-credentials/cc")

	api = newFakeAPI(t, map[string][]string{"ListServiceAccounts": {refusal + "permission_denied no"}, "ListCredentials": {own}, "RevokeCredential": {`{}`}})
	if got := api.run(t, "automation", "keys", "revoke", "ci"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "RevokeCredential").body, "automation-credentials/bb")
}

func TestNothingOfTheAnswerIsLost(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"GetIncident": {
		`{"incident":{"id":"i"},"transitions":[{"id":"t1"}],"deliveries":[{"id":"d1"}],"nextPageToken":"m"}`,
		`{"incident":{"id":"i"},"transitions":[{"id":"t2"}],"deliveries":[{"id":"d2"}]}`,
	}})
	got := api.run(t, "monitoring", "incidents", "get", "i", "--all", "-o", "json")
	requireText(t, "stdout", got.stdout, `"t1"`, `"t2"`, `"d1"`, `"d2"`)

	// The resource was made, so its name is printed, whatever the operation does.
	quickPolls(t)
	api = newFakeAPI(t, map[string][]string{"CreateVpc": {`{"vpc":{"name":"projects/p/vpcs/1"},"operationName":"operations/1"}`}, "GetOperation": {refusal + "permission_denied no"}})
	got = api.run(t, "vpc", "create", "--display-name", "x", "--wait", "-o", "json")
	if got.code == 0 {
		t.Error("code 0")
	}
	requireText(t, "stdout", got.stdout, "projects/p/vpcs/1")

	// The old codes stop working, so the new ones have to be seen.
	for _, args := range [][]string{{"-q"}, {"-o", "quiet"}, {}} {
		api = newFakeAPI(t, map[string][]string{"RegenerateRecoveryCodes": {`{"recoveryCodes":["one-code","two-code"]}`}})
		got = api.run(t, append([]string{"iam", "mfa", "regenerate-recovery-codes", "123456"}, args...)...)
		requireText(t, "stdout", got.stdout+got.stderr, "one-code", "two-code")
	}
}

// A short project name belongs to the organization of the profile that it is written to.
func TestAProfileKeepsItsProjectAsTyped(t *testing.T) {
	newFakeAPI(t, nil)
	config := filepath.Join(t.TempDir(), "config.yaml")
	for _, args := range [][]string{
		{"profile", "create", "work", "--endpoint", "https://api.example.com", "--organization", "acme", "--project", "web"},
		{"profile", "use", "work"},
		{"profile", "create", "home", "--endpoint", "https://api.example.com", "--organization", "organizations/beta", "--project", "shop"},
	} {
		if got := runCLI(t, "", append([]string{"--config", config}, args...)...); got.code != 0 {
			t.Fatalf("%v: %s", args, got.stderr)
		}
	}
	saved, err := os.ReadFile(config)
	if err != nil || strings.Contains(string(saved), "acme/projects/shop") || !strings.Contains(string(saved), "shop") {
		t.Fatalf("%v:\n%s", err, saved)
	}

	t.Setenv("METALHOST_PROFILE", "ci") // there is none yet
	if got := runCLI(t, "", "--config", config, "profile", "create", "ci", "--endpoint", "https://api.example.com", "--project", "projects/site", "--region", "d"); got.code != 0 {
		t.Fatal(got.stderr)
	}
}

// Whatever the file and the settings say, the command that is printed when the answer is lost sends
// the very same request.
func TestThePrintedCommandSendsTheSameRequest(t *testing.T) {
	const capitals = "AAAAAAAA-1111-4111-8111-111111111111"
	held := `{"interfaces":[{"id":"a","generation":"3","addresses":[{"leaseId":"l1","addressRange":"10.0.0.9/32"}]}]}`
	gone := `{"interfaces":[{"id":"a","generation":"4"}]}`
	for name, tc := range map[string]struct {
		file, method string
		args         []string
		answers      map[string][]string
	}{
		"an empty request ID in the file": {`{"displayName":"web","requestId":""}`, "ReservePublicIp", []string{"public-ip", "reserve"}, nil},
		"an empty request ID flag":        {`{"displayName":"web"}`, "ReservePublicIp", []string{"public-ip", "reserve", "--request-id", ""}, nil},
		"empty IDs of a rule":             {`{"id":"","requestId":"","projectName":"","spec":{"displayName":"CPU"}}`, "SaveAlertRule", []string{"monitoring", "rules", "save"}, nil},
		"a rule's ID in capitals":         {`{"id":"` + capitals + `","spec":{"displayName":"CPU"}}`, "SaveAlertRule", []string{"monitoring", "rules", "save"}, nil},
		"a request ID in capitals":        {`{"destination":{"kind":"EMAIL"}}`, "SaveAlertDestination", []string{"monitoring", "destinations", "save", "--request-id", capitals}, nil},
		"an address for a lease":          {`{"leaseId":"10.0.0.9"}`, "RemoveVmIpv4Alias", []string{"vm", "network", "alias", "remove", "virtual-machines/1"}, map[string][]string{"GetVmNetworkInterfaces": {held, held, gone}}},
		"the project of the file":         {`{"projectName":"projects/other","displayName":"x"}`, "CreateVpc", []string{"vpc", "create"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			answers := map[string][]string{tc.method: {noAnswer}}
			for method, texts := range tc.answers {
				answers[method] = texts
			}
			api := newFakeAPI(t, answers)
			file := filepath.Join(t.TempDir(), "request.json")
			if err := os.WriteFile(file, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("METALHOST_PROJECT", "projects/first")
			got := runCLI(t, "", append([]string{"--endpoint", api.url, "--region", "d", "--file", file}, tc.args...)...)
			requireCode(t, got, exitUnavailable)
			lines := strings.Split(strings.TrimSpace(got.stderr), "\n")

			api.answer(tc.method, `{}`)
			t.Setenv("METALHOST_PROJECT", "projects/second")
			if got := runCLI(t, "", shellSplit(strings.TrimSpace(lines[len(lines)-1]))[1:]...); got.code != 0 {
				t.Fatal(got.stderr)
			}
			sent := api.sent(tc.method)
			if len(sent) != 2 || sameJSON(sent[0].body) != sameJSON(sent[1].body) {
				t.Fatalf("not the same request:\n%v", sent)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(sent[0].body), &body); err != nil || body["requestId"] == "" || body["requestId"] == nil {
				t.Fatalf("no request ID: %v %v", err, body)
			}
		})
	}
}

// sameJSON writes JSON in one way, because the library varies its spaces.
func sameJSON(text string) string {
	var v any
	_ = json.Unmarshal([]byte(text), &v)
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestTheProjectOfTheFileMustNotContradictTheFlag(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"RemoveProjectMember": {`{}`}})
	api.stdin = `{"projectName":"projects/other"}`
	got := api.run(t, "project", "members", "remove", "users/1", "--file", "-")
	requireCode(t, got, 2)
	if len(api.sent("RemoveProjectMember")) != 0 {
		t.Fatal("removed from the project of the file")
	}
}

func TestARetryWithStdinSaysThatItNeedsTheInputAgain(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateLoadBalancer": {noAnswer}})
	api.stdin = `{"displayName":"web"}`
	got := api.run(t, "load-balancer", "create", "--file", "-")
	requireText(t, "stderr", got.stderr, "Run this, with the same input.")
}

func TestAnExpiredKeyDoesNotHideTheOneWithItsName(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"ListServiceAccounts": {`{}`}, "RevokeCredential": {`{}`},
		"ListCredentials": {`{"credentials":[{"name":"automation-credentials/old","displayName":"ci","expiresAtUnix":"5"},{"name":"automation-credentials/new","displayName":"ci","expiresAtUnix":"5000000000"}]}`}})
	if got := api.run(t, "automation", "keys", "revoke", "ci", "--yes"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "RevokeCredential").body, "automation-credentials/new")
}

func TestWhoamiWithoutAKeyIsNotSignedIn(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{})
	requireCode(t, api.run(t, "auth", "whoami"), exitUnauthacted)
}
