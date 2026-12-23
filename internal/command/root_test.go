package command

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionCommand(t *testing.T) {
	cmd := NewRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if out.String() == "" {
		t.Fatal("empty version output")
	}
}

func TestProfileCreateUseList(t *testing.T) {
	configPath := t.TempDir() + "/config.yaml"
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"--config", configPath, "profile", "create", "dev", "--endpoint", "http://127.0.0.1:8080"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	cmd = NewRootCommand()
	cmd.SetArgs([]string{"--config", configPath, "profile", "use", "dev"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd = NewRootCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--config", configPath, "profile", "list"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "* dev\n" {
		t.Fatalf("profile list = %q", out.String())
	}
}

func TestPublicCommandSurface(t *testing.T) {
	cmd := NewRootCommand()
	want := []string{
		"audit",
		"auth",
		"baremetal",
		"catalog",
		"disk",
		"firewall",
		"health",
		"iam",
		"network",
		"ops",
		"org",
		"profile",
		"project",
		"quota",
		"storage",
		"vm",
		"wallet",
		"webhook",
	}
	for _, name := range want {
		if _, _, err := cmd.Find([]string{name}); err != nil {
			t.Fatalf("missing command %q: %v", name, err)
		}
	}
	bareMetal, _, err := cmd.Find([]string{"baremetal"})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"catalog list", "catalog get", "catalog parts", "preview", "order",
		"orders list", "orders get", "orders cancel", "orders pay",
		"quotes list", "quotes get", "saved-prices list", "saved-prices get", "saved-prices delete",
		"handover get", "handover accept", "handover report",
		"contract list", "contract get", "contract schedule", "contract end", "contract keep",
		"autorenew-off", "invoices list", "invoices get", "invoices pdf",
		"list", "get", "power", "reinstall", "console",
	} {
		found, rest, err := bareMetal.Find(strings.Fields(path))
		if err != nil || len(rest) != 0 || found.Hidden || found.Short == "" {
			t.Fatalf("baremetal %s: found %q, left %v, hidden %v, %v", path, found.CommandPath(), rest, found.Hidden, err)
		}
	}
	for _, name := range []string{"offers", "available", "quote"} {
		if found, _, err := bareMetal.Find([]string{name}); err != nil || !found.Hidden {
			t.Fatalf("baremetal %s must stay, hidden, to say what replaced it: %v", name, err)
		}
	}
	if _, _, err := cmd.Find([]string{"admin"}); err == nil {
		t.Fatal("public CLI must not expose admin commands")
	}
}

// The API deletes only an empty project, so the question must not promise that what is in it goes too.
func TestProjectDeleteSaysItHasToBeEmpty(t *testing.T) {
	got := runCLI(t, "n\n", "project", "delete", "demo")
	if got.code != 1 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "the question", got.stderr, "it has to be empty", "projects/demo")
	if help := runCLI(t, "", "project", "delete", "--help"); !strings.Contains(help.stdout, "metalhost network delete NAME") {
		t.Fatalf("help:\n%s", help.stdout)
	}
}

func TestOrgDeleteSaysItMustHaveNoProjects(t *testing.T) {
	got := runCLI(t, "n\n", "org", "delete", "acme")
	if got.code != 1 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "the question", got.stderr, "it must have no projects", "organizations/acme")
	if help := runCLI(t, "", "org", "delete", "--help"); !strings.Contains(help.stdout, "metalhost project delete NAME") {
		t.Fatalf("help:\n%s", help.stdout)
	}
}
