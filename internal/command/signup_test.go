package command

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
)

// stubBrowser records the addresses a command opens, and opens nothing.
func stubBrowser(t *testing.T, result error) *[]string {
	t.Helper()
	var opened []string
	saved := openBrowser
	openBrowser = func(target string) error {
		opened = append(opened, target)
		return result
	}
	t.Cleanup(func() { openBrowser = saved })
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_PROJECT", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	return &opened
}

func runCLI(t *testing.T, stdin string, args ...string) cliResult {
	t.Helper()
	cmd := NewRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append([]string{"--config", filepath.Join(t.TempDir(), "config.yaml")}, args...))
	code := HandleError(&stderr, cmd.Execute())
	return cliResult{stdout.String(), stderr.String(), code}
}

func TestSignupOpensTheWebApp(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
		env        map[string]string
	}{
		{"no endpoint set", "https://app.metalhost.com/signup", nil, nil},
		{"production", "https://app.metalhost.com/signup", []string{"--endpoint", "https://api.metalhost.net"}, nil},
		{"another installation", "https://app.example.com/signup", []string{"--endpoint", "https://api.example.com"}, nil},
		{"flags of the old command", "https://app.metalhost.com/signup", []string{"--email", "a@example.com", "--display-name", "Acme"}, nil},
		{"a profile not made yet", "https://app.metalhost.com/signup", []string{"--profile", "work"}, nil},
		{"a profile not made yet, from the environment", "https://app.metalhost.com/signup", nil, map[string]string{"METALHOST_PROFILE": "work"}},
		{"a profile not made yet, another installation", "https://app.example.com/signup", []string{"--profile", "work", "--endpoint", "https://api.example.com"}, nil},
		{"a profile not made yet, an endpoint in the environment", "https://app.example.com/signup", []string{"--profile", "work"}, map[string]string{"METALHOST_ENDPOINT": "https://api.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened := stubBrowser(t, nil)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			got := runCLI(t, "", append([]string{"auth", "signup"}, tc.args...)...)
			if got.code != 0 || len(*opened) != 1 || (*opened)[0] != tc.want {
				t.Fatalf("code %d, opened %v:\n%s", got.code, *opened, got.stderr)
			}
			requireText(t, "stdout", got.stdout, tc.want, "metalhost init")
		})
	}
}

// Over SSH there is no browser: the address on the screen is then all there is.
func TestSignupPrintsTheAddressWithoutABrowser(t *testing.T) {
	stubBrowser(t, errors.New("no browser"))
	got := runCLI(t, "", "auth", "signup")
	if got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stdout", got.stdout, "https://app.metalhost.com/signup")
}

// An API address that says nothing about its web app must not send anyone to another one's.
func TestSignupRefusesAnUnknownInstallation(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer server.Close()
	opened := stubBrowser(t, nil)
	got := runCLI(t, "a@example.com\nAcme\nlong enough password\nlong enough password\n", "auth", "signup", "--endpoint", server.URL)
	if got.code != 2 || len(*opened) != 0 || calls != 0 {
		t.Fatalf("code %d, opened %v, %d calls:\n%s", got.code, *opened, calls, got.stderr)
	}
}

func TestInitSignupOpensTheWebAppThenLogsIn(t *testing.T) {
	api := &accountAPI{orgs: []string{"organizations/acme"}, defaultProject: "projects/main"}
	path := api.serve(t, "", nil)
	opened := stubBrowser(t, nil)

	// Profile, endpoint, sign up, Enter once the account exists, then the account's login.
	got := runCLI(t, "\n"+accountEndpoint+"\n3\n\na@example.com\na long password\n", "init", "--config", path)
	if got.code != 0 || len(*opened) != 1 || (*opened)[0] != "https://app.example.test/signup" {
		t.Fatalf("code %d, opened %v:\n%s", got.code, *opened, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "https://app.example.test/signup", "run `metalhost init` again and pick 4")
	if login := sent[*iamv1.LoginRequest](api); len(login) != 1 || login[0].GetEmail() != "a@example.com" || login[0].GetPassword() != "a long password" {
		t.Fatalf("logged in with %v", login)
	}
	if p := savedProfile(t, path, "default"); p.APIKey != accountKey || p.Project != "projects/main" || p.Organization != "organizations/acme" || p.Endpoint != accountEndpoint {
		t.Fatal("the profile of the new account was not saved")
	}
}

func TestWebApp(t *testing.T) {
	for endpoint, want := range map[string]string{
		"":                               "https://app.metalhost.com",
		"https://api.metalhost.net/":     "https://app.metalhost.com",
		"https://API.metalhost.com":      "https://app.metalhost.com",
		"https://api.eu.example.com":     "https://app.eu.example.com",
		"http://api.example.test:8443/x": "http://app.example.test:8443",
	} {
		if got, err := webApp(endpoint); err != nil || got != want {
			t.Errorf("webApp(%q) = %q, %v; want %q", endpoint, got, err, want)
		}
	}
	for _, endpoint := range []string{"http://127.0.0.1:8080", "http://localhost:8080", "https://example.com", "api.example.com", "://"} {
		if got, err := webApp(endpoint); err == nil {
			t.Errorf("webApp(%q) = %q, want an error", endpoint, got)
		}
	}
}
