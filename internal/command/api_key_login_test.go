package command

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/AES-Services/metalhost-cli/internal/config"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1/iamv1connect"
)

// keyAPI knows whose key is whose.
type keyAPI struct {
	iamv1connect.UnimplementedIamServiceHandler
	owners map[string]*iamv1.GetCallerIdentityResponse
}

func (a *keyAPI) GetCallerIdentity(_ context.Context, r *connect.Request[iamv1.GetCallerIdentityRequest]) (*connect.Response[iamv1.GetCallerIdentityResponse], error) {
	owner := a.owners[r.Header().Get("Authorization")]
	if owner == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, nil)
	}
	return connect.NewResponse(owner), nil
}

// keyLogin runs `auth login --api-key` with a key and returns the configuration it leaves.
func keyLogin(t *testing.T, key string, before func(endpoint string) *config.File, args ...string) (cliResult, *config.File, string) {
	t.Helper()
	isolatedMonitoringCLI(t)
	mux := http.NewServeMux()
	mux.Handle(iamv1connect.NewIamServiceHandler(&keyAPI{owners: map[string]*iamv1.GetCallerIdentityResponse{
		"Bearer ann-1": {Principal: "users/ann", AccessibleOrganizations: []string{"organizations/a"}},
		"Bearer ann-2": {Principal: "users/ann", AccessibleOrganizations: []string{"organizations/a"}},
		"Bearer bob-1": {Principal: "users/bob", AccessibleOrganizations: []string{"organizations/b"}},
	}}))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if before != nil {
		if err := config.Save(path, before(server.URL)); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Setenv("METALHOST_ENDPOINT", server.URL)
	}
	t.Setenv("METALHOST_API_KEY", key)
	got := runCLI(t, "", append([]string{"auth", "login", "--api-key", "--config", path}, args...)...)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return got, cfg, server.URL
}

func twoProfiles(endpoint string) *config.File {
	return &config.File{CurrentProfile: "prod", Profiles: map[string]*config.Profile{
		"prod": {Endpoint: endpoint, APIKey: "ann-1", Organization: "organizations/a", Project: "projects/a"},
		"ci":   {Endpoint: endpoint, APIKey: "expired", Organization: "organizations/a", Project: "projects/a"},
	}}
}

func TestAPIKeyLoginChangesOnlyTheActiveProfile(t *testing.T) {
	for name, tc := range map[string]struct {
		env, want string
		args      []string
	}{
		"current":           {want: "prod"},
		"METALHOST_PROFILE": {env: "ci", want: "ci"},
		"--profile":         {env: "prod", args: []string{"--profile", "ci"}, want: "ci"},
	} {
		t.Run(name, func(t *testing.T) {
			got, cfg, endpoint := keyLogin(t, "ann-2", func(endpoint string) *config.File {
				t.Setenv("METALHOST_PROFILE", tc.env)
				return twoProfiles(endpoint)
			}, tc.args...)
			requireCode(t, got, 0)
			requireText(t, "stdout", got.stdout, `stored API key for profile "`+tc.want+`"`)
			want := twoProfiles(endpoint)
			want.Profiles[tc.want].APIKey = "ann-2"
			for name, prof := range want.Profiles {
				if *cfg.Profiles[name] != *prof {
					t.Errorf("%s is %+v, want %+v", name, cfg.Profiles[name], prof)
				}
			}
			if cfg.CurrentProfile != "prod" {
				t.Errorf("current profile is %q", cfg.CurrentProfile)
			}
		})
	}
}

func TestAPIKeyLoginOnANewMachine(t *testing.T) {
	got, cfg, endpoint := keyLogin(t, "ann-1", nil)
	requireCode(t, got, 0)
	if cfg.CurrentProfile != "default" || len(cfg.Profiles) != 1 || *cfg.Profiles["default"] != (config.Profile{Endpoint: endpoint, APIKey: "ann-1"}) {
		t.Fatalf("saved %+v", cfg)
	}
}

func TestAPIKeyLoginDoesNotStoreAKeyThatIsRefused(t *testing.T) {
	got, cfg, endpoint := keyLogin(t, "wrong", twoProfiles)
	requireCode(t, got, exitUnauthacted)
	requireText(t, "stderr", got.stderr, "the key was not stored", endpoint)
	if cfg.Profiles["prod"].APIKey != "ann-1" {
		t.Fatalf("prod is %+v", cfg.Profiles["prod"])
	}
}

func TestAPIKeyLoginSendsNoKeyUnencrypted(t *testing.T) {
	got, cfg, _ := keyLogin(t, "ann-2", twoProfiles, "--endpoint", "http://api.example.test")
	requireCode(t, got, exitInvalid)
	requireText(t, "stderr", got.stderr, "http://api.example.test is not encrypted")
	if strings.Contains(got.stderr, "did not confirm") {
		t.Fatalf("a request was tried:\n%s", got.stderr)
	}
	if cfg.Profiles["prod"].APIKey != "ann-1" {
		t.Fatalf("prod is %+v", cfg.Profiles["prod"])
	}
}

func TestAPIKeyLoginOfAnotherAccountClearsItsDefaults(t *testing.T) {
	for _, profile := range []string{"prod", "ci"} { // with a key that still works, and one that does not
		got, cfg, endpoint := keyLogin(t, "bob-1", twoProfiles, "--profile", profile)
		requireCode(t, got, 0)
		requireText(t, "stderr", got.stderr, "The key belongs to users/bob.", "organization and project", "metalhost profile set "+profile)
		if *cfg.Profiles[profile] != (config.Profile{Endpoint: endpoint, APIKey: "bob-1"}) {
			t.Fatalf("%s is %+v", profile, cfg.Profiles[profile])
		}
	}
}

func TestAPIKeyLoginNeedsAProfileThatExists(t *testing.T) {
	got, cfg, _ := keyLogin(t, "ann-2", twoProfiles, "--profile", "typo")
	if got.code == 0 || len(cfg.Profiles) != 2 {
		t.Fatalf("exit %d, profiles %v", got.code, cfg.Profiles)
	}
	requireText(t, "stderr", got.stderr, "metalhost profile create typo")
}
