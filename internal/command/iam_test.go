package command

import (
	"os"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/AES-Services/metalhost-cli/internal/config"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
	projectv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1"
	supportv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/support/v1"
	webhooksv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/webhooks/v1"
)

func TestQuietPrintsOnlyTheSecret(t *testing.T) {
	for command, want := range map[string]string{
		"iam keys create --display-name ci":                          "the-secret\n",
		"iam keys rotate prefix --yes":                               "the-secret\n",
		"iam mfa verify mfa-devices/1 --code 123456":                 "code-1\ncode-2\n",
		"iam members invite --email bob@example.com":                 "the-secret\n",
		"iam invites accept --token a-token":                         "the-secret\n",
		"webhook create --url https://hooks.example.com/x --event *": "the-secret\n",
	} {
		t.Run(command, func(t *testing.T) {
			api := &accountAPI{}
			got := runCLI(t, "", append(strings.Fields(command), "--quiet", "--config", api.signedIn(t))...)
			if got.code != 0 || got.stdout != want {
				t.Fatalf("code %d, stdout %q, want %q\n%s", got.code, got.stdout, want, got.stderr)
			}
		})
	}
}

// What cannot be undone is asked at a terminal. A script goes on as before.
func TestChangesThatCannotBeUndoneAsk(t *testing.T) {
	for command, change := range map[string]string{
		"iam keys revoke api-keys/1":                        "RevokeApiKey",
		"iam keys rotate prefix":                            "RotateApiKey",
		"iam sessions logout":                               "Logout",
		"iam sessions revoke-others":                        "RevokeAllOtherSessions",
		"iam mfa revoke mfa-devices/1":                      "RevokeMFADevice",
		"iam members remove --principal bob@example.com":    "RemoveOrgMember",
		"iam user request-email-change --new-email b@c.de":  "RequestEmailChange",
		"iam password reset --token t --new a-new-password": "ResetPassword",
		"webhook delete webhook-subscriptions/builds":       "DeleteSubscription",
	} {
		t.Run(command, func(t *testing.T) {
			run := func(t *testing.T, stdin string, extra ...string) (*accountAPI, cliResult) {
				api := &accountAPI{}
				return api, runCLI(t, stdin, append(append(strings.Fields(command), "--config", api.signedIn(t)), extra...)...)
			}
			t.Run("in a script", func(t *testing.T) {
				api, got := run(t, "")
				if got.code != 0 || got.stderr == "" || strings.Contains(got.stdout, "(empty)") {
					t.Fatalf("code %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
				}
				requireChanges(t, api, change)
			})
			atTerminal(t)
			t.Run("no", func(t *testing.T) {
				api, got := run(t, "n\n")
				if got.code == 0 {
					t.Fatal("exit 0 after nothing was done")
				}
				requireChanges(t, api)
			})
			t.Run("yes", func(t *testing.T) {
				api, got := run(t, "y\n")
				if got.code != 0 {
					t.Fatal(got.stderr)
				}
				requireChanges(t, api, change)
			})
			t.Run("--yes", func(t *testing.T) {
				api, got := run(t, "", "--yes")
				if got.code != 0 {
					t.Fatal(got.stderr)
				}
				requireChanges(t, api, change)
			})
		})
	}
}

func TestWhatDoesNotExistIsNotReportedAsRemoved(t *testing.T) {
	for _, command := range []string{
		"iam members remove --principal users/nobody",
		"iam members update-role --principal nobody@example.com --role viewer",
		"iam invites revoke --invite-id invite-9",
		"iam mfa revoke mfa-devices/9",
		"webhook delete webhook-subscriptions/nothing",
	} {
		t.Run(command, func(t *testing.T) {
			api := &accountAPI{}
			got := runCLI(t, "", append(strings.Fields(command), "--config", api.signedIn(t))...)
			if got.code != exitNotFound {
				t.Fatalf("code %d, want %d:\n%s%s", got.code, exitNotFound, got.stdout, got.stderr)
			}
			requireChanges(t, api)
		})
	}
}

func TestChangesWithoutWhatToChangeAreRefused(t *testing.T) {
	for _, command := range []string{
		"iam user update users/a",
		"iam notifications mark-read",
		"iam members remove",
		"iam members update-role --principal users/bob",
		"iam members invite",
		"iam invites revoke",
		"iam user request-email-change",
		"iam password forgot",
		"iam password change --current old",
		"iam mfa verify mfa-devices/1",
		"project update main",
		"org update acme",
		"webhook create",
		"webhook update webhook-subscriptions/builds",
	} {
		t.Run(command, func(t *testing.T) {
			api := &accountAPI{}
			got := runCLI(t, "", append(strings.Fields(command), "--config", api.signedIn(t))...)
			if got.code != exitInvalid {
				t.Fatalf("code %d, want %d:\n%s%s", got.code, exitInvalid, got.stdout, got.stderr)
			}
			requireChanges(t, api)
		})
	}
}

func TestMemberIsFoundByEmail(t *testing.T) {
	api := &accountAPI{}
	path := api.signedIn(t)
	if got := runCLI(t, "", "iam", "members", "update-role", "--principal", "Bob@example.com", "--role", "viewer", "--config", path); got.code != 0 {
		t.Fatal(got.stderr)
	}
	got := runCLI(t, "", "iam", "members", "remove", "--principal", "bob@example.com", "--config", path)
	if got.code != 0 || got.stdout != "Removed users/bob (bob@example.com) from organizations/acme.\n" {
		t.Fatalf("code %d, stdout %q:\n%s", got.code, got.stdout, got.stderr)
	}
	if r := sent[*iamv1.UpdateOrgMemberRoleRequest](api)[0]; r.GetPrincipal() != "users/bob" {
		t.Errorf("changed the role of %q", r.GetPrincipal())
	}
	if r := sent[*iamv1.RemoveOrgMemberRequest](api)[0]; r.GetPrincipal() != "users/bob" {
		t.Errorf("removed %q", r.GetPrincipal())
	}
}

func TestLogoutForgetsTheRevokedKey(t *testing.T) {
	api := &accountAPI{}
	path := api.serve(t, "default", map[string]*config.Profile{
		"default": {Endpoint: accountEndpoint, APIKey: accountKey},
		"same":    {Endpoint: accountEndpoint, APIKey: accountKey},
		"other":   {Endpoint: accountEndpoint, APIKey: "another-key"},
	})
	if got := runCLI(t, "", "iam", "sessions", "logout", "--config", path); got.code != 0 {
		t.Fatal(got.stderr)
	}
	for name, want := range map[string]string{"default": "", "same": "", "other": "another-key"} {
		if savedProfile(t, path, name).APIKey != want {
			t.Errorf("profile %s has the wrong key", name)
		}
	}
}

// A key from the environment belongs to no profile, and logging out writes no config file.
func TestLogoutWithAKeyOfTheEnvironmentLeavesTheConfigAlone(t *testing.T) {
	api := &accountAPI{}
	path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint, APIKey: "another-key"}})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("METALHOST_API_KEY", accountKey)
	if got := runCLI(t, "", "iam", "sessions", "logout", "--config", path); got.code != 0 {
		t.Fatal(got.stderr)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("the config file changed")
	}
}

func TestRotatingTheKeyInUseSaysSo(t *testing.T) {
	for prefix, told := range map[string]bool{accountKey[:8]: true, "another": false} {
		api := &accountAPI{}
		got := runCLI(t, "", "iam", "keys", "rotate", prefix, "--config", api.signedIn(t))
		if got.code != 0 || strings.Contains(got.stderr, "the key you are signed in with") != told {
			t.Errorf("prefix %s: code %d:\n%s", prefix, got.code, got.stderr)
		}
	}
}

func TestRevokingTheOnlyMFADeviceSaysSo(t *testing.T) {
	api := &accountAPI{}
	got := runCLI(t, "", "iam", "mfa", "revoke", "mfa-devices/1", "--config", api.signedIn(t))
	requireText(t, "stderr", got.stderr, "your only one")
}

func TestPasswordsAreReadFromStdin(t *testing.T) {
	api := &accountAPI{}
	path := api.signedIn(t)
	if got := runCLI(t, "old-password\nnew-password\n", "iam", "password", "change", "--config", path); got.code != 0 {
		t.Fatal(got.stderr)
	}
	if r := sent[*iamv1.ChangePasswordRequest](api)[0]; r.GetCurrentPassword() != "old-password" || r.GetNewPassword() != "new-password" {
		t.Error("sent other passwords")
	}
	if got := runCLI(t, "the-token\nnew-password\n", "iam", "password", "reset", "--config", path); got.code != 0 {
		t.Fatal(got.stderr)
	}
	if r := sent[*iamv1.ResetPasswordRequest](api)[0]; r.GetToken() != "the-token" || r.GetNewPassword() != "new-password" {
		t.Error("sent another token or password")
	}
}

func TestANewPasswordIsTypedTwice(t *testing.T) {
	atTerminal(t)
	for stdin, code := range map[string]int{"old\nnew-password\nnew-password\n": 0, "old\nnew-password\nnew-pasword\n": exitInvalid} {
		api := &accountAPI{}
		got := runCLI(t, stdin, "iam", "password", "change", "--config", api.signedIn(t))
		if got.code != code || len(api.changes()) != map[bool]int{true: 1}[code == 0] {
			t.Errorf("code %d, want %d, changed %v:\n%s", got.code, code, api.changes(), got.stderr)
		}
	}
}

func TestNotificationsAreThoseOfTheProfilesOrganization(t *testing.T) {
	api := &accountAPI{}
	path := api.signedIn(t)
	for _, command := range []string{"iam notifications list", "iam notifications mark-read --all"} {
		if got := runCLI(t, "", append(strings.Fields(command), "--config", path)...); got.code != 0 {
			t.Fatal(got.stderr)
		}
	}
	if org := sent[*iamv1.ListNotificationsRequest](api)[0].GetOrganizationName(); org != "organizations/acme" {
		t.Errorf("listed those of %q", org)
	}
	if org := sent[*iamv1.MarkNotificationsReadRequest](api)[0].GetOrganizationName(); org != "organizations/acme" {
		t.Errorf("marked those of %q", org)
	}
}

func TestProjectCreateNamesTheProjectAfterItsSlug(t *testing.T) {
	api := &accountAPI{}
	path := api.signedIn(t)
	for want, args := range map[string][]string{"web": nil, "The web": {"--display-name", "The web"}} {
		api.requests = nil
		got := runCLI(t, "", append([]string{"project", "create", "web", "--org", "acme", "--config", path}, args...)...)
		if got.code != 0 {
			t.Fatal(got.stderr)
		}
		if name := sent[*projectv1.CreateProjectRequest](api)[0].GetDisplayName(); name != want {
			t.Errorf("display name %q, want %q", name, want)
		}
	}
}

func TestOrgCreate(t *testing.T) {
	api := &accountAPI{}
	got := runCLI(t, "", "org", "create", "organizations/globex", "--quiet", "--config", api.signedIn(t))
	if got.code != 0 || got.stdout != "organizations/globex\n" {
		t.Fatalf("code %d, stdout %q:\n%s", got.code, got.stdout, got.stderr)
	}
	requireChanges(t, api, "CreateWorkspace")
	if r := sent[*iamv1.CreateWorkspaceRequest](api)[0]; r.GetSlug() != "globex" || r.GetDisplayName() != "globex" {
		t.Fatalf("created %v", r)
	}
}

func TestReplyReopensATicketOnlyWhenAsked(t *testing.T) {
	api := &accountAPI{}
	path := api.signedIn(t)
	for i, args := range [][]string{nil, {"--reopen"}} {
		got := runCLI(t, "", append([]string{"support", "ticket", "reply", "tickets/1", "--body", "hello", "--config", path}, args...)...)
		if got.code != 0 {
			t.Fatal(got.stderr)
		}
		if reopen := sent[*supportv1.ReplyTicketRequest](api)[i].GetReopen(); reopen != (i == 1) {
			t.Errorf("%v: reopen %v", args, reopen)
		}
	}
}

func TestWebhookAddressFlags(t *testing.T) {
	const hook = "https://hooks.example.com/x"
	for _, command := range []string{"create --event *", "update webhook-subscriptions/builds"} {
		for _, tc := range []struct {
			name, host string
			args       []string
			told       bool
		}{
			{"--url", "api.example.test", []string{"--url", hook}, false},
			{"the old --endpoint", "api.example.test", []string{"--endpoint", hook}, true},
			{"--url with the API's --endpoint", "api.other.example.test", []string{"--url", hook, "--endpoint", "https://api.other.example.test"}, false},
		} {
			t.Run(command+" "+tc.name, func(t *testing.T) {
				api := &accountAPI{}
				args := append([]string{"webhook"}, strings.Fields(command)...)
				got := runCLI(t, "", append(append(args, tc.args...), "--config", api.signedIn(t))...)
				if got.code != 0 || api.hosts[0] != tc.host {
					t.Fatalf("code %d, asked %v:\n%s", got.code, api.hosts, got.stderr)
				}
				url := ""
				for _, r := range sent[*webhooksv1.CreateSubscriptionRequest](api) {
					url = r.GetEndpointUrl()
				}
				for _, r := range sent[*webhooksv1.UpdateSubscriptionRequest](api) {
					url = r.GetEndpointUrl()
				}
				if url != hook {
					t.Errorf("the webhook calls %q", url)
				}
				if told := strings.Contains(got.stderr, "use --url"); told != tc.told {
					t.Errorf("stderr:\n%s", got.stderr)
				}
			})
		}
	}
}

func TestWebhookWithoutEventsSaysThatItGetsNothing(t *testing.T) {
	api := &accountAPI{}
	got := runCLI(t, "", "webhook", "create", "--url", "https://hooks.example.com/x", "--config", api.signedIn(t))
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	requireText(t, "stderr", got.stderr, "gets nothing yet", "webhook update webhook-subscriptions/new --event")
}

func TestWebhookUpdateChangesOnlyWhatIsGiven(t *testing.T) {
	for args, want := range map[string]*webhooksv1.UpdateSubscriptionRequest{
		"--event compute.vm.*": {EventTypes: []string{"compute.vm.*"}, ReplaceEventTypes: true},
		"--replace-events":     {ReplaceEventTypes: true},
		"--state PAUSED":       {State: proto.String("PAUSED")},
	} {
		api := &accountAPI{}
		got := runCLI(t, "", append(append([]string{"webhook", "update", "webhook-subscriptions/builds"}, strings.Fields(args)...), "--config", api.signedIn(t))...)
		if got.code != 0 {
			t.Fatal(got.stderr)
		}
		want.Name = "webhook-subscriptions/builds"
		if r := sent[*webhooksv1.UpdateSubscriptionRequest](api)[0]; r.String() != want.String() {
			t.Errorf("%s: sent %v, want %v", args, r, want)
		}
	}
}
