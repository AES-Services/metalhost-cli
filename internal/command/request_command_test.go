package command

import (
	"strings"
	"testing"
)

func TestRequestFromFlags(t *testing.T) {
	const vpc = `{"vpc":{"name":"projects/p/vpcs/1","displayName":"web","version":"4"}}`
	api := newFakeAPI(t, map[string][]string{"GetVpc": {vpc}, "UpdateVpc": {`{"operationName":"operations/2"}`}, "DeleteVpc": {`{}`}, "CreateVpc": {vpc}})

	if got := api.run(t, "vpc", "create", "--display-name", "web"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "CreateVpc").body, `"projectName":"projects/p"`, `"displayName":"web"`, `"requestId":"`)

	// The version is the current one, and the text to repeat the request names it.
	got := api.run(t, "vpc", "update", "projects/p/vpcs/1", "--display-name", "new")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "UpdateVpc").body, `"expectedVersion":"4"`, `"displayName":"new"`)
	requireText(t, "stderr", got.stderr, "--expected-version 4", "--request-id ")

	// Repeating it does not read the version again: the change may have been made.
	reads := len(api.sent("GetVpc"))
	got = api.run(t, "vpc", "delete", "projects/p/vpcs/1", "--yes", "--expected-version", "3", "--request-id", "5b84a7cc-93ed-4a00-8f46-9a86a68da846")
	if got.code != 0 || len(api.sent("GetVpc")) != reads {
		t.Fatalf("code %d, calls %+v", got.code, api.calls)
	}
	requireText(t, "the request", api.only(t, "DeleteVpc").body, `"expectedVersion":"3"`, `"requestId":"5b84a7cc-93ed-4a00-8f46-9a86a68da846"`)
}

func TestRequestFromAFileAndFlags(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVpcSubnet": {`{}`}})
	api.stdin = `{"displayName":"front","ipv4Range":"10.1.0.0/24"}`
	got := api.run(t, "vpc", "subnet", "create", "projects/p/vpcs/1", "--file", "-", "--dns", "1.1.1.1")
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "the request", api.only(t, "CreateVpcSubnet").body, `"vpcName":"projects/p/vpcs/1"`, `"displayName":"front"`, `"ipv4Range":"10.1.0.0/24"`)

	// Which of the two is meant is not for the program to guess.
	if got := api.run(t, "vpc", "subnet", "create", "projects/p/vpcs/1", "--file", "-", "--display-name", "back"); got.code != exitInvalid {
		t.Errorf("code %d", got.code)
	}

	for body, want := range map[string]string{
		`{"display_nam":"x"}`: "display_nam",
		`{"displayName":7}`:   "displayName",
		`[]`:                  "",
		``:                    "empty",
	} {
		api := newFakeAPI(t, nil)
		api.stdin = body
		got := api.run(t, "vpc", "subnet", "create", "projects/p/vpcs/1", "--file", "-")
		if got.code != exitInvalid || len(api.calls) != 0 {
			t.Errorf("%s: code %d, calls %+v", body, got.code, api.calls)
		}
		requireText(t, "stderr", got.stderr, want)
	}
}

func TestRequestsRefusedBeforeTheyAreSent(t *testing.T) {
	for _, args := range [][]string{
		{"vpc", "create"},
		{"vpc", "get"},
		{"vpc", "update", "projects/p/vpcs/1", "--name", "projects/p/vpcs/2"},
		{"vpc", "get", "a", "b"},
		{"vpc", "list", "web"},
	} {
		api := newFakeAPI(t, nil)
		if got := api.run(t, args...); got.code != exitInvalid || len(api.calls) != 0 {
			t.Errorf("%v: code %d, calls %+v:\n%s", args, got.code, api.calls, got.stderr)
		}
	}
}

func TestRequestAsksAtATerminal(t *testing.T) {
	asTerminal(t, true)
	for answer, sent := range map[string]int{"n\n": 0, "y\n": 1} {
		api := newFakeAPI(t, map[string][]string{"GetVpc": {`{"vpc":{"name":"projects/p/vpcs/1","version":"4"}}`}, "DeleteVpc": {`{}`}})
		api.stdin = answer
		got := api.run(t, "vpc", "delete", "projects/p/vpcs/1")
		if len(api.sent("DeleteVpc")) != sent || (got.code == 0) != (sent == 1) {
			t.Errorf("%q: code %d, calls %+v", answer, got.code, api.calls)
		}
	}
}

// Nobody knows whether a change without an answer was made.
func TestRequestWithoutAnAnswer(t *testing.T) {
	api := newFakeAPI(t, map[string][]string{"CreateVpc": {noAnswer}})
	got := api.run(t, "vpc", "create", "--display-name", "web")
	if got.code != exitUnavailable {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "--request-id")

	api = newFakeAPI(t, map[string][]string{"CreateVpc": {refusal + "already_exists taken"}})
	if got := api.run(t, "vpc", "create", "--display-name", "web"); got.code != exitAlreadyExists {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
}

// A security group keeps the rules and the name that the person does not mention.
func TestSecurityGroupUpdateKeepsTheRest(t *testing.T) {
	const group = `{"securityGroup":{"name":"projects/p/securityGroups/1","displayName":"web","etag":"2-1","rules":[{"protocol":"tcp","port":443,"cidr":"0.0.0.0/0"}]}}`
	api := newFakeAPI(t, map[string][]string{"GetSecurityGroup": {group}, "UpdateSecurityGroup": {group}})
	if got := api.run(t, "security-group", "update", "projects/p/securityGroups/1", "--display-name", "new"); got.code != 0 {
		t.Fatal(got.stderr)
	}
	body := api.only(t, "UpdateSecurityGroup").body
	requireText(t, "the request", body, `"displayName":"new"`, `"2-1"`)
	if !strings.Contains(body, `443`) && !strings.Contains(body, "updateMask") {
		t.Errorf("the rules are lost: %s", body)
	}
}

func TestWaitThatFails(t *testing.T) {
	quickPolls(t)
	api := newFakeAPI(t, map[string][]string{
		"CreateVpc":    {`{"vpc":{"name":"projects/p/vpcs/1"},"operationName":"operations/1"}`},
		"GetOperation": {`{"operation":{"name":"operations/1","state":"STATE_RUNNING"}}`, noAnswer, `{"operation":{"name":"operations/1","state":"STATE_FAILED","failureReason":"no space"}}`},
	})
	got := api.run(t, "vpc", "create", "--display-name", "web", "--wait")
	if got.code != exitGeneric {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "The request was accepted. Waiting for operations/1", "The API does not answer", "no space")
}
