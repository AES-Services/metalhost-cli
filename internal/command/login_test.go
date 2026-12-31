package command

import (
	"strings"
	"testing"

	"github.com/AES-Services/metalhost-cli/internal/config"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
	projectv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1"
)

func TestLoginGoesToTheAPIOfTheProfile(t *testing.T) {
	const other = "https://api.other.example.test"
	for _, tc := range []struct {
		name, want string
		args       []string
		env        map[string]string
	}{
		{"the current profile", "api.example.test", nil, nil},
		{"--profile", "api.other.example.test", []string{"--profile", "work"}, nil},
		{"METALHOST_PROFILE", "api.other.example.test", nil, map[string]string{"METALHOST_PROFILE": "work"}},
		{"a new profile", "api.metalhost.net", []string{"--profile", "new"}, nil},
		{"--endpoint", "api.other.example.test", []string{"--endpoint", other + "/"}, nil},
		{"METALHOST_ENDPOINT", "api.other.example.test", nil, map[string]string{"METALHOST_ENDPOINT": other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &accountAPI{}
			path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint}, "work": {Endpoint: other}})
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			got := runCLI(t, "a long password\n", append([]string{"auth", "login", "--email", "a@example.com", "--config", path}, tc.args...)...)
			if got.code != 0 || len(api.hosts) == 0 || api.hosts[0] != tc.want {
				t.Fatalf("code %d, asked %v, want %s:\n%s", got.code, api.hosts, tc.want, got.stderr)
			}
		})
	}
}

func TestLoginSavesToTheProfileOfTheEnvironment(t *testing.T) {
	api := &accountAPI{}
	path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint, APIKey: "of-default"}, "work": {Endpoint: accountEndpoint}})
	t.Setenv("METALHOST_PROFILE", "work")
	if got := runCLI(t, "a long password\n", "auth", "login", "--email", "a@example.com", "--config", path); got.code != 0 {
		t.Fatal(got.stderr)
	}
	if key := savedProfile(t, path, "default").APIKey; key != "of-default" {
		t.Error("the login overwrote the key of another profile")
	}
	if key := savedProfile(t, path, "work").APIKey; key != accountKey {
		t.Error("the login was not saved to the profile")
	}
}

func TestLoginSendsNoPasswordWithoutEncryption(t *testing.T) {
	api := &accountAPI{}
	path := api.serve(t, "", nil)
	got := runCLI(t, "a long password\n", "auth", "login", "--email", "a@example.com", "--endpoint", "http://api.example.test", "--config", path)
	if got.code != exitInvalid || len(api.hosts) != 0 {
		t.Fatalf("code %d, asked %v:\n%s", got.code, api.hosts, got.stderr)
	}
}

func TestLoginRemovesDefaultsOfAnotherAccount(t *testing.T) {
	for _, tc := range []struct {
		name, org, project string
		kept               bool
	}{
		{"own", "organizations/acme", "organizations/acme/projects/main", true},
		{"own, by its short name", "acme", "projects/main", true},
		{"another's", "organizations/globex", "organizations/globex/projects/main", false},
		{"own organization, another's project", "organizations/acme", "organizations/globex/projects/main", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &accountAPI{orgs: []string{"organizations/acme"}}
			path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint, Organization: tc.org, Project: tc.project}})
			got := runCLI(t, "a long password\n", "auth", "login", "--email", "a@example.com", "--config", path)
			if got.code != 0 {
				t.Fatal(got.stderr)
			}
			p := savedProfile(t, path, "default")
			if kept := p.Organization == tc.org && p.Project == tc.project; kept != tc.kept || (!kept && p.Organization+p.Project != "") {
				t.Fatalf("saved organization %q and project %q", p.Organization, p.Project)
			}
			if told := strings.Contains(got.stderr, "metalhost init"); told == tc.kept {
				t.Fatalf("stderr:\n%s", got.stderr)
			}
		})
	}
}

func TestLoginWithASecondFactor(t *testing.T) {
	for name, stdin := range map[string]string{"code": "a long password\n123456\n", "recovery code": "a long password\nrecovery\na-recovery-code\n"} {
		t.Run(name, func(t *testing.T) {
			api := &accountAPI{mfa: true}
			path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint}})
			got := runCLI(t, stdin, "auth", "login", "--email", "a@example.com", "--config", path)
			if got.code != 0 || savedProfile(t, path, "default").APIKey != accountKey {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
		})
	}
}

func TestMFASubmitAsksForTheCode(t *testing.T) {
	api := &accountAPI{mfa: true}
	path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint}})
	got := runCLI(t, "123456\n", "auth", "mfa-submit", "--challenge", "challenge", "--config", path)
	if got.code != 0 || savedProfile(t, path, "default").APIKey != accountKey {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
}

func TestBrowserLoginSaysHowToSignInInstead(t *testing.T) {
	api := &accountAPI{}
	path := api.serve(t, "default", map[string]*config.Profile{"default": {Endpoint: accountEndpoint}})
	got := runCLI(t, "", "auth", "login", "--oidc", "google", "--config", path)
	if got.code != exitInvalid {
		t.Fatalf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "not available from the CLI yet", "https://app.example.test", "Developers > Personal API keys", "metalhost auth login --api-key")
	if strings.Contains(got.stderr, "redirect_uri") {
		t.Errorf("stderr:\n%s", got.stderr)
	}
}

func TestLinkingSaysThatNothingChanged(t *testing.T) {
	api := &accountAPI{}
	got := runCLI(t, "", "auth", "link", "--oidc", "google", "--config", api.signedIn(t))
	if got.code != exitInvalid {
		t.Fatalf("code %d", got.code)
	}
	requireText(t, "stderr", got.stderr, "not available from the CLI yet", "Nothing was changed")
}

func TestInitWithAGoogleAccountUsesAnAPIKey(t *testing.T) {
	api := &accountAPI{orgs: []string{"organizations/acme"}, defaultProject: "projects/main"}
	path := api.serve(t, "", nil)
	got := runCLI(t, "\n"+accountEndpoint+"\n4\n"+accountKey+"\n", "init", "--config", path)
	if got.code != 0 || savedProfile(t, path, "default").APIKey != accountKey {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "https://app.example.test", "Developers > Personal API keys")
}

func TestInitKeepsAProfileThatIsNotToBeOverwritten(t *testing.T) {
	api := &accountAPI{}
	path := api.signedIn(t)
	before := savedProfile(t, path, "default")
	got := runCLI(t, "\nn\n", "init", "--config", path)
	if got.code == 0 || savedProfile(t, path, "default") != before {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "nothing was changed")
}

func TestInitPicksAProjectOfTheChosenOrganization(t *testing.T) {
	api := &accountAPI{orgs: []string{"organizations/acme", "organizations/globex"}, projects: []*projectv1.Project{
		{Name: "organizations/acme/projects/a", Parent: "organizations/acme"},
		{Name: "organizations/globex/projects/b", Parent: "organizations/globex"},
		{Name: "organizations/globex/projects/c", Parent: "organizations/globex"},
	}}
	path := api.serve(t, "", nil)
	got := runCLI(t, "\n"+accountEndpoint+"\n1\n"+accountKey+"\n2\n2\n", "init", "--config", path)
	if got.code != 0 {
		t.Fatal(got.stderr)
	}
	if p := savedProfile(t, path, "default"); p.Organization != "organizations/globex" || p.Project != "organizations/globex/projects/c" {
		t.Fatalf("saved organization %q and project %q", p.Organization, p.Project)
	}
}

func TestInitSavesTheOrganizationOfTheDefaultProject(t *testing.T) {
	api := &accountAPI{orgs: []string{"organizations/acme", "organizations/globex"}, defaultProject: "organizations/globex/projects/b"}
	path := api.serve(t, "", nil)
	got := runCLI(t, "\n"+accountEndpoint+"\n1\n"+accountKey+"\n", "init", "--config", path)
	if org := savedProfile(t, path, "default").Organization; got.code != 0 || org != "organizations/globex" {
		t.Fatalf("code %d, organization %q:\n%s", got.code, org, got.stderr)
	}
}

func TestInitMakesTheFirstProject(t *testing.T) {
	api := &accountAPI{orgs: []string{"organizations/acme"}}
	path := api.serve(t, "", nil)
	got := runCLI(t, "\n"+accountEndpoint+"\n1\n"+accountKey+"\nweb\n\n", "init", "--config", path)
	if p := savedProfile(t, path, "default"); got.code != 0 || p.Project != "organizations/acme/projects/web" {
		t.Fatalf("code %d, project %q:\n%s", got.code, p.Project, got.stderr)
	}
}

func TestInitSavesTheSignInWithoutAProject(t *testing.T) {
	for name, api := range map[string]*accountAPI{
		"the project was not created": {orgs: []string{"organizations/acme"}, noProjects: true},
		"no organization yet":         {},
		"no list of datacenters":      {noDatacenters: true},
	} {
		t.Run(name, func(t *testing.T) {
			path := api.serve(t, "", nil)
			got := runCLI(t, "\n"+accountEndpoint+"\n1\n"+accountKey+"\nweb\n\n", "init", "--config", path)
			if got.code != 0 || savedProfile(t, path, "default").APIKey != accountKey {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "output", got.stdout+got.stderr, map[bool]string{true: "metalhost project create", false: "metalhost org create"}[api.noProjects])
		})
	}
}

func TestInitLogsInWithASecondFactor(t *testing.T) {
	api := &accountAPI{mfa: true, orgs: []string{"organizations/acme"}, defaultProject: "projects/main"}
	path := api.serve(t, "", nil)
	got := runCLI(t, "\n"+accountEndpoint+"\n2\na@example.com\n a password with spaces \n123456\n", "init", "--config", path)
	if got.code != 0 || savedProfile(t, path, "default").APIKey != accountKey {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	if password := sent[*iamv1.LoginRequest](api)[0].GetPassword(); password != " a password with spaces " {
		t.Fatalf("sent the password %q", password)
	}
}
