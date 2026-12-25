package command

import (
	"strings"
	"testing"
)

func TestCompletionNamesTheShells(t *testing.T) {
	got := runCLI(t, "", "__complete", "completion", "")
	if got.code != 0 || !strings.HasPrefix(got.stdout, "bash\nzsh\nfish\npowershell\n:4\n") {
		t.Errorf("code %d:\n%s", got.code, got.stdout)
	}
}

func TestCompletionRefusesAnotherShell(t *testing.T) {
	got := runCLI(t, "", "completion", "tcsh")
	if got.code != exitInvalid || got.stdout != "" {
		t.Errorf("code %d:\n%s", got.code, got.stdout)
	}
	requireText(t, "stderr", got.stderr, `"tcsh"`, "bash, zsh, fish or powershell")
}
