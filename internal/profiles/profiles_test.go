package profiles

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AES-Services/metalhost-cli/internal/config"
)

// run executes `profile args...` on a configuration file and returns the output.
func run(t *testing.T, path string, args ...string) (string, error) {
	t.Helper()
	cmd := NewCommand(func() string { return path }, fmt.Errorf)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func saved(t *testing.T, cfg *config.File) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	return path
}

func load(t *testing.T, path string) *config.File {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestListIsSorted(t *testing.T) {
	cfg := &config.File{CurrentProfile: "c", Profiles: map[string]*config.Profile{}}
	for _, name := range strings.Split("hgfedcba", "") {
		cfg.Profiles[name] = &config.Profile{}
	}
	out, err := run(t, saved(t, cfg), "list")
	if err != nil || out != "  a\n  b\n* c\n  d\n  e\n  f\n  g\n  h\n" {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestCreateKeepsAnExistingProfile(t *testing.T) {
	old := config.Profile{Endpoint: "https://api.example.test", Project: "projects/p", APIKey: "secret"}
	path := saved(t, &config.File{Profiles: map[string]*config.Profile{"ci": &old}})
	_, err := run(t, path, "create", "ci", "--endpoint", "https://other.example.test")
	if err == nil || !strings.Contains(err.Error(), "metalhost profile set ci") {
		t.Fatalf("other settings: %v", err)
	}
	// The same command again, as in a script that runs on every build.
	out, err := run(t, path, "create", "ci", "--endpoint", "https://api.example.test", "--project", "projects/p")
	if err != nil || !strings.Contains(out, "already exists with these settings") {
		t.Fatalf("same settings: %v\n%s", err, out)
	}
	if got := load(t, path).Profiles["ci"]; *got != old {
		t.Fatalf("profile is now %+v", got)
	}
}

func TestCreateMakesTheFirstProfileTheCurrentOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if _, err := run(t, path, "create", "dev", "--endpoint", "https://api.example.test", "--region", "dal"); err != nil {
		t.Fatal(err)
	}
	cfg := load(t, path)
	if cfg.CurrentProfile != "dev" || *cfg.Profiles["dev"] != (config.Profile{Endpoint: "https://api.example.test", Region: "dal"}) {
		t.Fatalf("%+v", cfg)
	}
}

func TestAProfileDoesNotTakeAnUnencryptedEndpoint(t *testing.T) {
	path := saved(t, &config.File{Profiles: map[string]*config.Profile{"dev": {Endpoint: "https://api.example.test"}}})
	for _, args := range [][]string{{"create", "new"}, {"set", "dev"}} {
		_, err := run(t, path, append(args, "--endpoint", "http://api.example.test")...)
		if err == nil || !strings.Contains(err.Error(), "http://api.example.test is not encrypted") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if cfg := load(t, path); len(cfg.Profiles) != 1 || cfg.Profiles["dev"].Endpoint != "https://api.example.test" {
		t.Fatalf("saved %+v", cfg.Profiles)
	}
}

func TestSetChangesOnlyWhatIsNamed(t *testing.T) {
	path := saved(t, &config.File{Profiles: map[string]*config.Profile{"dev": {Endpoint: "https://api.example.test", Project: "projects/p", Region: "dal", APIKey: "secret"}}})
	if _, err := run(t, path, "set", "dev", "--project", "", "--format", "json"); err != nil {
		t.Fatal(err)
	}
	want := config.Profile{Endpoint: "https://api.example.test", Region: "dal", Format: "json", APIKey: "secret"}
	if got := load(t, path).Profiles["dev"]; *got != want {
		t.Fatalf("profile is %+v", got)
	}
	if _, err := run(t, path, "set", "dev"); err == nil || !strings.Contains(err.Error(), "name what to change: --endpoint, --format,") {
		t.Fatalf("without a flag: %v", err)
	}
	if _, err := run(t, path, "set", "dev", "--format", "xml"); err == nil {
		t.Fatal("an unknown format was saved")
	}
}

func TestAMissingProfileIsAnError(t *testing.T) {
	path := saved(t, &config.File{CurrentProfile: "dev", Profiles: map[string]*config.Profile{"dev": {}}})
	for _, args := range [][]string{{"delete", "prod"}, {"use", "prod"}, {"set", "prod", "--region", "x"}} {
		if out, err := run(t, path, args...); !errors.Is(err, config.ErrProfileNotFound) || out != "" {
			t.Errorf("%v: %v %q", args, err, out)
		}
	}
	if _, err := run(t, path, "delete", "dev"); err != nil {
		t.Fatal(err)
	}
	if cfg := load(t, path); len(cfg.Profiles) != 0 || cfg.CurrentProfile != "" {
		t.Fatalf("%+v", cfg)
	}
}
