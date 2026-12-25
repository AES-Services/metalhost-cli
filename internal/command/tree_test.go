package command

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// allCommands gives every command of the CLI, the root first.
func allCommands() []*cobra.Command {
	root := NewRootCommand()
	root.InitDefaultHelpCmd()
	all := []*cobra.Command{root}
	for i := 0; i < len(all); i++ {
		all = append(all, all[i].Commands()...)
	}
	for _, cmd := range all {
		cmd.InitDefaultHelpFlag()
	}
	return all
}

// takesNoArgument reports whether the Use line has nothing but the name of the command.
func takesNoArgument(cmd *cobra.Command) bool {
	return len(strings.Fields(cmd.Use)) == 1
}

// `vm create web-1` must not make a machine with another name. The hidden commands without an
// argument are gone: they refuse whatever they are given.
func TestCommandsRefuseExtraWords(t *testing.T) {
	for _, cmd := range allCommands() {
		if cmd.Runnable() && !cmd.Hidden && !cmd.HasSubCommands() && takesNoArgument(cmd) && cmd.ValidateArgs([]string{"extra"}) == nil {
			t.Errorf("%s takes an extra word and ignores it", cmd.CommandPath())
		}
	}
}

// A script that says `vm stopp web-1` has to notice that nothing was stopped.
func TestGroupsRefuseUnknownSubcommands(t *testing.T) {
	stubBrowser(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("sent %s", r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer server.Close()
	t.Setenv("METALHOST_ENDPOINT", server.URL)
	t.Setenv("METALHOST_API_KEY", "test")

	for _, group := range allCommands() {
		if !group.HasAvailableSubCommands() || !takesNoArgument(group) {
			continue
		}
		path := group.CommandPath()
		closest := map[string]string{"no-such-command": ""}
		for _, sub := range group.Commands() {
			if name := sub.Name(); sub.IsAvailableCommand() {
				closest[name+name[len(name)-1:]] = name
			}
		}
		for _, word := range slices.Sorted(maps.Keys(closest)) {
			got := runCLI(t, "", append(strings.Fields(path)[1:], word)...)
			if got.code != exitInvalid || got.stdout != "" || !strings.Contains(got.stderr, word) {
				t.Errorf("%s %s: exit %d and %d bytes on stdout, want exit %d and an error about %q:\n%s",
					path, word, got.code, len(got.stdout), exitInvalid, word, got.stderr)
				break
			}
			// The word as it was typed contains the name, so it does not count.
			others := strings.NewReplacer(word, "", path, "").Replace(got.stderr)
			if !strings.Contains(others, closest[word]) {
				t.Errorf("%s %s: the error does not name %q:\n%s", path, word, closest[word], got.stderr)
				break
			}
		}
	}
}

// The commands in the documents, in the help and in the messages have to exist.
func TestWrittenCommandsExist(t *testing.T) {
	type text struct{ where, code string }
	var texts []text

	docs, err := filepath.Glob("../../docs/*.md")
	if err != nil || len(docs) == 0 {
		t.Fatalf("docs: %v, %v", docs, err)
	}
	for _, path := range append(docs, "../../README.md") {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, code := range markdownCode(string(data)) {
			texts = append(texts, text{filepath.Base(path), code})
		}
	}
	for _, cmd := range allCommands() {
		texts = append(texts, text{cmd.CommandPath() + " --help", cmd.Long}, text{cmd.CommandPath() + " --help", cmd.Example})
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range sources {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if value, err := strconv.Unquote(lit.Value); err == nil {
					texts = append(texts, text{path, value})
				}
			}
			return true
		})
	}

	checked := map[string]int{}
	seen := map[string]bool{}
	for _, text := range texts {
		for _, words := range writtenCommands(text.code) {
			checked[text.where]++
			line := "metalhost " + strings.Join(words, " ")
			if err := checkWritten(words); err != nil && !seen[text.where+line] {
				seen[text.where+line] = true
				t.Errorf("%s: `%s`: %v", text.where, line, err)
			}
		}
	}
	if checked["README.md"] == 0 || checked["COMMAND_REFERENCE.md"] == 0 {
		t.Errorf("found no commands in the documents: %v", checked)
	}
}

func TestCheckWritten(t *testing.T) {
	for line, want := range map[string]string{
		"metalhost vm create --image ubuntu-26-04 --wait # makes it": "",
		"metalhost --profile work vm list -o json | jq .":            "",
		"metalhost vm start|stop NAME [--wait]":                      "",
		"metalhost vm create --imge ubuntu-26-04":                    "no flag --imge",
		"metalhost vm create \\\n  --imge ubuntu-26-04":              "no flag --imge",
		"metalhost vm start|stopp NAME":                              `"stopp"`,
		"metalhost vm create web-1":                                  `"web-1"`,
		"metalhost machines list":                                    `"machines"`,
	} {
		commands := writtenCommands(line)
		if len(commands) != 1 {
			t.Fatalf("%q: found %q", line, commands)
		}
		err := checkWritten(commands[0])
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v, want %q", line, err, want)
		}
	}
}

var inlineCode = regexp.MustCompile("`([^`\n]+)`")

// markdownCode gives the code blocks and the `code` of a document, without its prose.
func markdownCode(doc string) []string {
	var code []string
	for i, part := range strings.Split(doc, "```") {
		if i%2 == 1 {
			code = append(code, part)
			continue
		}
		for _, m := range inlineCode.FindAllStringSubmatch(part, -1) {
			code = append(code, m[1])
		}
	}
	return code
}

var (
	commandStart = regexp.MustCompile(`(?:^|[\s"'(` + "`" + `]|\./)metalhost[ \t]+`)
	nextLine     = regexp.MustCompile(`\\\n\s*`)
)

// writtenCommands gives the words after each `metalhost` in a text.
func writtenCommands(text string) [][]string {
	var found [][]string
	for line := range strings.Lines(nextLine.ReplaceAllString(text, " ")) {
		for _, at := range commandStart.FindAllStringIndex(line, -1) {
			words := slices.DeleteFunc(shellWords(line[at[1]:]), func(word string) bool { return word == "..." })
			// `metalhost COMMAND --help` stands for any command.
			if len(words) > 0 && strings.ContainsAny(words[0][:1], "-abcdefghijklmnopqrstuvwxyz") {
				found = append(found, words)
			}
		}
	}
	return found
}

// shellWords splits a command at spaces and stops where the shell would end it. A quoted part
// stays one word.
func shellWords(line string) []string {
	var words []string
	var word strings.Builder
	var quote rune
	end := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	for _, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			word.WriteRune(r)
		case (r == '"' || r == '\'') && (word.Len() == 0 || strings.HasSuffix(word.String(), "=")):
			quote = r
			word.WriteRune(r)
		case r == ' ' || r == '\t' || r == '\n':
			end()
		case r == '#' && word.Len() == 0, r == '|' && word.Len() == 0, strings.ContainsRune("`;&<>)\"'", r):
			end()
			return words
		default:
			word.WriteRune(r)
		}
	}
	end()
	return words
}

// checkWritten follows the words of a command through the tree. `start|stop` stands for two
// commands; what is in brackets may be left out.
func checkWritten(words []string) error {
	for i, word := range words {
		if strings.HasPrefix(word, "-") {
			break
		}
		if first, rest, ok := strings.Cut(word, "|"); ok && strings.ToLower(word) == word {
			for _, choice := range append([]string{first}, strings.Split(rest, "|")...) {
				if err := checkWritten(slices.Concat(words[:i], []string{choice}, words[i+1:])); err != nil {
					return err
				}
			}
			return nil
		}
	}

	root := NewRootCommand()
	root.InitDefaultHelpCmd()
	cmd, rest, err := root.Find(words)
	if err != nil {
		return err
	}
	cmd.InitDefaultHelpFlag()
	var args []string
	for i := 0; i < len(rest); i++ {
		word := strings.Trim(rest[i], "[]")
		if word == "--" {
			args = append(args, rest[i+1:]...)
			break
		}
		if !strings.HasPrefix(word, "-") {
			args = append(args, word)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(word, "-"), "=")
		flag := cmd.Flag(name)
		if !strings.HasPrefix(word, "--") {
			flag = cmd.Flags().ShorthandLookup(name)
			if flag == nil {
				flag = cmd.InheritedFlags().ShorthandLookup(name)
			}
		}
		if flag == nil {
			return fmt.Errorf("%s has no flag %s", cmd.CommandPath(), word)
		}
		if !hasValue && flag.NoOptDefVal == "" {
			i++
		}
	}
	if len(args) > 0 && takesNoArgument(cmd) {
		return fmt.Errorf("%s has no subcommand and takes no argument %q", cmd.CommandPath(), args[0])
	}
	return nil
}
