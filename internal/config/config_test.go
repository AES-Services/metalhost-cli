package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMissingFile(t *testing.T) {
	cfg, err := Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profiles == nil {
		t.Fatal("profiles map is nil")
	}
}

func TestActiveMergesEnvironment(t *testing.T) {
	t.Setenv("METALHOST_ENDPOINT", "https://env.example.com")
	t.Setenv("METALHOST_API_KEY", "env-key")
	cfg := &File{
		CurrentProfile: "dev",
		Profiles: map[string]*Profile{
			"dev": {Endpoint: "https://profile.example.com"},
		},
	}
	prof, name, err := cfg.Active("")
	if err != nil {
		t.Fatal(err)
	}
	if name != "dev" {
		t.Fatalf("name = %q", name)
	}
	if prof.Endpoint != "https://env.example.com" || prof.APIKey != "env-key" {
		t.Fatalf("profile = %+v", prof)
	}
}

func TestSaveUsesOwnerOnlyPermissions(t *testing.T) {
	path := t.TempDir() + "/config.yaml"
	if err := Save(path, &File{Profiles: map[string]*Profile{"dev": {Endpoint: "x"}}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("perm = %v", got)
	}
}

func TestSaveClosesAFileOthersCanRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("current_profile: old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, &File{Profiles: map[string]*Profile{"dev": {APIKey: "secret"}}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("perm = %v", got)
	}
}

// A second name of the old file still has the old content: the file was replaced, not written over,
// so there is no moment at which it is half written.
func TestSaveReplacesTheFileInOneStep(t *testing.T) {
	dir := t.TempDir()
	path, before := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "before.yaml")
	if err := Save(path, &File{CurrentProfile: "old"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, before); err != nil {
		t.Skip(err)
	}
	if err := Save(path, &File{CurrentProfile: "new"}); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{path: "new", before: "old"} {
		if cfg, err := Load(file); err != nil || cfg.CurrentProfile != want {
			t.Errorf("%s: %+v, %v", filepath.Base(file), cfg, err)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("files left behind: %v, %v", files, err)
	}
}

func TestSaveKeepsALink(t *testing.T) {
	dir := t.TempDir()
	path, target := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "dotfiles.yaml")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
	if err := Save(path, &File{CurrentProfile: "dev"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link is gone: %v, %v", info, err)
	}
	if cfg, err := Load(target); err != nil || cfg.CurrentProfile != "dev" {
		t.Fatalf("target: %+v, %v", cfg, err)
	}
}

func TestLoadOfABrokenFileNamesItWithoutItsValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("profiles:\n  dev: mha_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "line 2") || strings.Contains(err.Error(), "mha_") {
		t.Fatalf("error = %v", err)
	}
}

func TestAProfileWithoutSettingsIsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("current_profile: dev\nprofiles:\n  dev:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("METALHOST_ENDPOINT", "https://env.example.com")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if prof, name, err := cfg.Active("dev"); err != nil || name != "dev" || prof.Endpoint != "https://env.example.com" {
		t.Fatalf("Active = %+v, %q, %v", prof, name, err)
	}
}

func TestActiveNameTakesTheFlagThenTheEnvironment(t *testing.T) {
	cfg := &File{CurrentProfile: "current", Profiles: map[string]*Profile{"current": {}}}
	for _, tc := range []struct{ flag, env, want string }{
		{"flag", "env", "flag"}, {"", "env", "env"}, {"", "", "current"}, {" ", " ", "current"},
	} {
		t.Setenv("METALHOST_PROFILE", tc.env)
		if got := cfg.ActiveName(tc.flag); got != tc.want {
			t.Errorf("flag %q, environment %q: %q, want %q", tc.flag, tc.env, got, tc.want)
		}
	}
	if _, _, err := cfg.Active("other"); !errors.Is(err, ErrProfileNotFound) {
		t.Errorf("a profile that does not exist: %v", err)
	}
}
