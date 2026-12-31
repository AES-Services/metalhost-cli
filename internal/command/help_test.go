package command

import (
	"slices"
	"strings"
	"testing"
)

// The help repeats rules of the server. A list of images goes stale, so it says where the list is.
func TestHelpSaysWhatTheServerDoes(t *testing.T) {
	for _, tc := range []struct {
		path, flag string
		want       []string
		not        []string
	}{
		{"vm resize", "cpu-class", []string{"has now"}, []string{"new CPU class"}},
		{"vm create", "user-data", []string{"is added to it when it has a password or an SSH key", "MIME multipart"}, []string{"owns user creation"}},
		{"baremetal order", "os-image", []string{"metalhost vm image list", "order page of the web app"}, []string{"ubuntu-24-04", "ubuntu-22-04"}},
		{"baremetal reinstall", "os-image", []string{"metalhost vm image list", "reinstall page of the web app"}, []string{"ubuntu-24-04", "ubuntu-22-04"}},
	} {
		cmd := findCommand(NewRootCommand(), strings.Fields(tc.path)...)
		if cmd == nil {
			t.Fatalf("no command %q", tc.path)
		}
		usage := cmd.Flags().Lookup(tc.flag).Usage
		for _, text := range tc.want {
			if !strings.Contains(usage, text) {
				t.Errorf("%s --%s does not say %q: %s", tc.path, tc.flag, text, usage)
			}
		}
		for _, text := range tc.not {
			if strings.Contains(usage, text) {
				t.Errorf("%s --%s says %q: %s", tc.path, tc.flag, text, usage)
			}
		}
	}

	resize := findCommand(NewRootCommand(), "vm", "resize")
	if strings.Contains(resize.Short, "class") || !strings.Contains(resize.Long, "vm from-backup --snapshot BACKUP --cpu-class CLASS") {
		t.Errorf("vm resize: %s\n%s", resize.Short, resize.Long)
	}
	// The commands it gives have to work as they are printed.
	for line := range strings.Lines(resize.Long) {
		words := strings.Fields(line)
		if len(words) < 4 || words[0] != "metalhost" {
			continue
		}
		cmd, _, err := NewRootCommand().Find(words[1:])
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		for flag := range strings.Lines(cmd.Flags().FlagUsages()) {
			if name := strings.Fields(flag)[0]; strings.Contains(flag, "(required)") && !slices.Contains(words, name) {
				t.Errorf("%q lacks %s", strings.TrimSpace(line), name)
			}
		}
	}
}
