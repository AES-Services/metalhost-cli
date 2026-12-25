package command

import (
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/AES-Services/metalhost-cli/internal/output"
)

// resolveOne fetches a single resource by name. It prefers a dedicated Get RPC;
// for kinds that only expose List (network, ssh-key, file-share) it transparently
// lists every page and filters by name, so `get KIND NAME` / `describe` work
// uniformly across all kinds.
func resolveOne(cmd *cobra.Command, cc *commandContext, h *resourceHandler, name string) (proto.Message, error) {
	if h.get != nil {
		msg, err := h.get(cmd, cc, name)
		if err != nil {
			return nil, err
		}
		return unwrapSingleResource(msg), nil
	}
	if h.list == nil {
		return nil, fmt.Errorf("`%s` cannot be fetched by name", h.kind)
	}
	return getViaList(cmd, cc, h, name)
}

// getViaList implements get-by-name for list-only kinds: page through the
// collection and return the element whose `name` matches.
func getViaList(cmd *cobra.Command, cc *commandContext, h *resourceHandler, name string) (proto.Message, error) {
	parent := projectOf(name)
	if parent == "" && h.parent != nil {
		var err error
		if parent, err = h.parent(cc); err != nil {
			return nil, err
		}
	}
	msg, err := h.list(cmd, cc, parent, pageFlags{all: true, pageSize: 200})
	if err != nil {
		return nil, err
	}
	m := msg.ProtoReflect()
	fd := primaryRepeatedField(m)
	if fd == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("%s %q not found", h.kind, name))
	}
	items := m.Get(fd).List()
	for i := 0; i < items.Len(); i++ {
		item := items.Get(i).Message()
		if nf := item.Descriptor().Fields().ByName("name"); nf != nil && item.Get(nf).String() == name {
			return item.Interface(), nil
		}
	}
	return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("%s %q not found", h.kind, name))
}

// projectOf is the project in the full name of a resource, or "".
func projectOf(name string) string {
	parts := strings.Split(name, "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "projects" {
			return strings.Join(parts[:i+2], "/")
		}
	}
	return ""
}

// mustExist fails for a resource that is not there. The API answers the delete of an SSH key or a
// file share that does not exist like one that was deleted.
func mustExist(cmd *cobra.Command, cc *commandContext, kind, name string) error {
	h, ok := lookupResource(kind)
	if !ok {
		return unknownKindErr(kind)
	}
	_, err := resolveOne(cmd, cc, h, name)
	return err
}

// unwrapSingleResource turns a single-resource response envelope (e.g.
// GetDiskResponse{disk}) into the bare resource message it wraps, so
// `get KIND NAME -o yaml` prints the resource itself — which `apply` can then
// consume verbatim under `spec:`. Responses that aren't a single singular
// message field are returned unchanged.
func unwrapSingleResource(msg proto.Message) proto.Message {
	m := msg.ProtoReflect()
	fields := m.Descriptor().Fields()
	if fields.Len() != 1 {
		return msg
	}
	f := fields.Get(0)
	if f.Kind() != protoreflect.MessageKind || f.IsList() || f.IsMap() {
		return msg
	}
	return m.Get(f).Message().Interface()
}

// The unified, kubectl-style verbs (get/describe/delete) operate over the
// resource registry so the same grammar works for every kind:
//
//	metalhost get vm           # list
//	metalhost get vm web-1     # get one
//	metalhost describe disk d  # full detail
//	metalhost delete disk d    # delete, after a question
//
// They sit alongside the per-service subtrees (`metalhost vm list`, …), which
// remain for command-specific flags and actions.

func unknownKindErr(kind string) error {
	return refuse("unknown kind %q; known kinds: %s", kind, strings.Join(resourceKinds(), ", "))
}

func newGetCommand(opts *rootOptions) *cobra.Command {
	var pages pageFlags
	cmd := &cobra.Command{
		Use:               "get KIND [NAME]",
		Short:             "List resources of a kind, or get one by name",
		Long:              "Unified read verb. KIND is a resource type (vm, disk, network, project, …). With no NAME it lists; with a NAME it fetches that one resource.",
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: verbCompletion(opts),
		Example: examples(`
  metalhost get vm
  metalhost get vm web-1
  metalhost get disk --all -o json
  metalhost get project --org organizations/acme`),
		RunE: func(cmd *cobra.Command, args []string) error {
			h, ok := lookupResource(args[0])
			if !ok {
				return unknownKindErr(args[0])
			}
			cc, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			if len(args) == 2 {
				msg, err := resolveOne(cmd, cc, h, args[1])
				if err != nil {
					return err
				}
				return cc.write(msg)
			}
			parent := ""
			if h.parent != nil {
				if parent, err = h.parent(cc); err != nil {
					return err
				}
			}
			pages.all = pages.all || filtersRegion(cmd)
			msg, err := h.list(cmd, cc, parent, pages)
			if err != nil {
				return err
			}
			narrowToRegion(cmd, cc, msg)
			return cc.write(msg)
		},
	}
	addPageFlags(cmd, &pages)
	return cmd
}

func newDescribeCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:               "describe KIND NAME",
		Short:             "Show the full details of a single resource",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: verbCompletion(opts),
		Example: examples(`
  metalhost describe vm web-1
  metalhost describe disk data -o yaml`),
		RunE: func(cmd *cobra.Command, args []string) error {
			h, ok := lookupResource(args[0])
			if !ok {
				return unknownKindErr(args[0])
			}
			cc, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			msg, err := resolveOne(cmd, cc, h, args[1])
			if err != nil {
				return err
			}
			return cc.write(msg)
		},
	}
}

// deleteCommands are the commands that delete a kind of resource. "delete KIND" runs them, so that it
// asks the same questions and says the same as they do.
var deleteCommands = map[string]string{
	"vm": "vm delete", "ssh-key": "vm ssh-key delete", "disk": "disk delete", "file-share": "file-share delete",
	"network": "network delete", "vpc": "vpc delete", "public-ip": "public-ip release",
	"load-balancer": "load-balancer delete", "security-group": "security-group delete",
	"webhook": "webhook delete", "project": "project delete",
}

func newDeleteCommand(opts *rootOptions) *cobra.Command {
	var yes, deleteDisks bool
	cmd := &cobra.Command{
		Use:   "delete KIND NAME",
		Short: "Delete a resource by name",
		Long: `Delete a resource by name. It does what the delete command of that kind does, for example
"metalhost vm delete NAME". A deleted VM leaves its disks, and they are still billed; to delete them
too, add --delete-disks.`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: verbCompletion(opts),
		Example: examples(`
  metalhost delete vm web-1
  metalhost delete disk data-1 --yes --wait`),
		RunE: func(cmd *cobra.Command, args []string) error {
			h, ok := lookupResource(args[0])
			if !ok {
				return unknownKindErr(args[0])
			}
			if h.kind == "baremetal" {
				return refuse("a server is not deleted by name here: end its contract with `metalhost baremetal contract end NAME`, or give back a server without a contract with `metalhost baremetal release NAME`")
			}
			words := strings.Fields(deleteCommands[h.kind])
			own, _, err := cmd.Root().Find(words)
			if err != nil || len(words) == 0 || own.Name() != words[len(words)-1] {
				return refuse("`metalhost delete %s` is not supported", h.kind)
			}
			if yes {
				if err := own.Flags().Set("yes", "true"); err != nil {
					return err
				}
			}
			if deleteDisks {
				if own.Flags().Lookup("delete-disks") == nil {
					return refuse("--delete-disks is only for `metalhost delete vm`")
				}
				if err := own.Flags().Set("delete-disks", "true"); err != nil {
					return err
				}
			}
			if own.Annotations == nil {
				own.Annotations = map[string]string{}
			}
			own.Annotations[alwaysAsks] = "yes"
			own.SetContext(cmd.Context())
			return own.RunE(own, args[1:])
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the question")
	cmd.Flags().BoolVar(&deleteDisks, "delete-disks", false, "with a VM, also delete its disks and everything on them")
	return cmd
}

// writeDeleted renders the result of a delete-style RPC consistently: a friendly confirmation
// for empty responses (DeleteXResponse{}), or the message itself when it carries an async
// Operation. Used by both the unified `delete` verb and the per-service `X delete` commands.
func writeDeleted(cmd *cobra.Command, cc *commandContext, what, name string, msg proto.Message) error {
	if isEmptyResponse(msg) {
		switch strings.ToLower(cc.profile.Format) {
		case "json", "yaml":
			return output.Write(cmd.OutOrStdout(), cc.profile.Format, msg)
		case "name", "quiet":
			fmt.Fprintln(cmd.OutOrStdout(), name)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Deleted %s %s\n", what, name)
		return nil
	}
	return cc.write(msg)
}

// isEmptyResponse reports whether a proto message has no populated fields (e.g. DeleteXResponse{}).
func isEmptyResponse(msg proto.Message) bool {
	if msg == nil {
		return true
	}
	empty := true
	msg.ProtoReflect().Range(func(protoreflect.FieldDescriptor, protoreflect.Value) bool {
		empty = false
		return false
	})
	return empty
}

// verbCompletion completes the KIND for arg 0 and the NAME for arg 1.
func verbCompletion(opts *rootOptions) completionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		switch len(args) {
		case 0:
			out := make([]string, 0)
			for _, k := range resourceKinds() {
				if toComplete == "" || strings.HasPrefix(k, toComplete) {
					out = append(out, k)
				}
			}
			return out, cobra.ShellCompDirectiveNoFileComp
		case 1:
			if h, ok := lookupResource(args[0]); ok {
				return completeNames(opts, kindOfVerb(h.kind))(cmd, nil, toComplete)
			}
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
}
