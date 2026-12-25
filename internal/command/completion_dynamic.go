package command

import (
	"context"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// completionFunc is cobra's dynamic-completion signature.
type completionFunc func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective)

// completionTime is how long a TAB may take. The shell shows nothing while it waits.
var completionTime = 3 * time.Second

// completeNames suggests the names of one kind of resource for the first argument.
func completeNames(opts *rootOptions, kindName string) completionFunc {
	complete := completeFlag(opts, kindName)
	return func(cmd *cobra.Command, args []string, typed string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return complete(cmd, args, typed)
	}
}

// completeFlag suggests the names of one kind of resource for a flag: the display name or hostname,
// and the ID of what has none or shares it. Any error (no project, network failure) yields no
// suggestions rather than a broken prompt.
func completeFlag(opts *rootOptions, kindName string) completionFunc {
	return func(cmd *cobra.Command, _ []string, typed string) ([]string, cobra.ShellCompDirective) {
		kind := nameKinds[kindName]
		if kind.list == "" {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		cc, err := typedContext(cmd, opts)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		ctx, cancel := context.WithTimeout(opts.context(), completionTime)
		defer cancel()
		cmd.SetContext(ctx)
		scopes, _, err := scopesOf(cmd, cc, kind)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var names, labels []string
		times := map[string]int{}
		for _, scope := range scopes {
			err := eachListed(cmd, cc, kind, scope, func(item protoreflect.Message) {
				label := displayName(item)
				if label == "" {
					label = stringSubField(item, "hostname")
				}
				names, labels = append(names, ownName(item)), append(labels, label)
				times[label]++
			})
			if err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
		}
		var out []string
		for i, name := range names {
			id, label := lastPart(name), labels[i]
			switch {
			case strings.Contains(typed, "/"):
				if strings.HasPrefix(name, typed) {
					out = append(out, name+"\t"+label)
				}
			case label != "" && times[label] == 1 && !strings.ContainsAny(label, " \t/") && strings.HasPrefix(label, typed):
				out = append(out, label+"\t"+id)
			case strings.HasPrefix(id, typed):
				out = append(out, id+"\t"+label)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}
