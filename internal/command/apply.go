package command

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"gopkg.in/yaml.v3"

	storagev1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/storage/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/storage/v1/storagev1connect"
)

// applyKind is a kind of resource that `apply` creates and changes.
type applyKind struct {
	word       string   // the CLI's word for it
	kinds      []string // what a manifest may call it, as kindKey writes it
	collection string   // the part of its name before the ID

	empty func() proto.Message
	// create makes the resource in a project. With a key used before, it answers with the one made then.
	create func(ctx context.Context, c storagev1connect.StorageServiceClient, project string, res proto.Message, key string) (proto.Message, error)
	read   func(cmd *cobra.Command, c storagev1connect.StorageServiceClient, name string) (proto.Message, error)
	update func(ctx context.Context, c storagev1connect.StorageServiceClient, res proto.Message, mask *fieldmaskpb.FieldMask) (proto.Message, error)
	// answer wraps a resource the way update answers, for when there is nothing to update.
	answer func(res proto.Message) proto.Message

	defaults map[string]any    // of a create, where leaving the field out would mean something else
	mutable  []string          // fields an update takes
	status   []string          // fields Metalhost sets, which are different whenever the file is older
	elsewise map[string]string // fields another command changes, and that command
}

var applyKinds = []*applyKind{
	{
		word: "disk", kinds: []string{"disk", "disks"}, collection: "disks",
		empty: func() proto.Message { return &storagev1.Disk{} },
		create: func(ctx context.Context, c storagev1connect.StorageServiceClient, project string, res proto.Message, key string) (proto.Message, error) {
			return answerOf(c.CreateDisk(ctx, backupRequest(&storagev1.CreateDiskRequest{Parent: project, Disk: res.(*storagev1.Disk)}, key)))
		},
		read: func(cmd *cobra.Command, c storagev1connect.StorageServiceClient, name string) (proto.Message, error) {
			resp, err := c.GetDisk(cmd.Context(), connect.NewRequest(&storagev1.GetDiskRequest{Name: name}))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetDisk(), nil
		},
		update: func(ctx context.Context, c storagev1connect.StorageServiceClient, res proto.Message, mask *fieldmaskpb.FieldMask) (proto.Message, error) {
			return answerOf(c.UpdateDisk(ctx, connect.NewRequest(&storagev1.UpdateDiskRequest{Disk: res.(*storagev1.Disk), UpdateMask: mask})))
		},
		answer: func(res proto.Message) proto.Message {
			return &storagev1.UpdateDiskResponse{Disk: res.(*storagev1.Disk)}
		},
		mutable:  []string{"display_name", "labels", "annotations"},
		status:   []string{"state", "state_message", "attached_vm", "create_time_unix", "update_time_unix"},
		elsewise: map[string]string{"size_gib": "metalhost disk resize"},
	},
	{
		word: "backup-schedule", collection: "snapshot-schedules",
		kinds: []string{"snapshotschedule", "snapshotschedules", "backupschedule", "backupschedules"},
		empty: func() proto.Message { return &storagev1.SnapshotSchedule{} },
		create: func(ctx context.Context, c storagev1connect.StorageServiceClient, project string, res proto.Message, key string) (proto.Message, error) {
			schedule := res.(*storagev1.SnapshotSchedule)
			schedule.ProjectName = project
			return answerOf(c.CreateSnapshotSchedule(ctx, backupRequest(&storagev1.CreateSnapshotScheduleRequest{Schedule: schedule}, key)))
		},
		read: readSnapshotSchedule,
		update: func(ctx context.Context, c storagev1connect.StorageServiceClient, res proto.Message, mask *fieldmaskpb.FieldMask) (proto.Message, error) {
			return answerOf(c.UpdateSnapshotSchedule(ctx, connect.NewRequest(&storagev1.UpdateSnapshotScheduleRequest{Schedule: res.(*storagev1.SnapshotSchedule), UpdateMask: mask})))
		},
		answer: func(res proto.Message) proto.Message {
			return &storagev1.UpdateSnapshotScheduleResponse{Schedule: res.(*storagev1.SnapshotSchedule)}
		},
		// As in `backup-schedule create`: who asks for a schedule wants it to run.
		defaults: map[string]any{"enabled": true},
		mutable:  []string{"cadence", "hour_utc", "minute_utc", "weekday_utc", "retention_count", "enabled", "display_name"},
		status:   []string{"next_run_at_unix", "last_run_status", "last_run_error", "last_run_at_unix"},
	},
}

func answerOf[T any](resp *connect.Response[T], err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	return any(resp.Msg).(proto.Message), nil
}

// readSnapshotSchedule looks the schedule up among those of its project: there is no call for one.
func readSnapshotSchedule(cmd *cobra.Command, c storagev1connect.StorageServiceClient, name string) (proto.Message, error) {
	project, _, _ := strings.Cut(name, "/snapshot-schedules/")
	page, err := invokeList(cmd, c.ListSnapshotSchedules, &storagev1.ListSnapshotSchedulesRequest{ProjectName: project, PageSize: 100}, true)
	if err != nil {
		return nil, err
	}
	for _, s := range page.(*storagev1.ListSnapshotSchedulesResponse).GetSchedules() {
		if s.GetName() == name {
			return s, nil
		}
	}
	return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("%s was not found", name))
}

// applyManifest is what a file asks for.
type applyManifest struct {
	kind   *applyKind
	parent string
	spec   map[string]any
}

func newApplyCommand(opts *rootOptions) *cobra.Command {
	var file, kind, parent, key string
	cmd := &cobra.Command{
		Use:   "apply -f FILE",
		Short: "Create or change a disk or a backup schedule from a file",
		Long: `Create or change a disk or a backup schedule from a YAML or JSON file.

The file is either
  - an envelope: "kind" (Disk or SnapshotSchedule), optionally "parent" (the project), and "spec"
    with the fields of the resource, or
  - the fields alone, as "metalhost get disk NAME -o yaml" prints them. Then pass --kind.

With a "name" among the fields, that resource is changed: only what is different is sent, and a
field you leave out stays as it is. To clear a field, write it empty, as in "labels: {}".
Without a "name", a new resource is created in the project of --parent, of the file, or of your
profile. "-f -" reads the file from standard input.

A VM is created with "metalhost vm apply -f FILE".`,
		Example: examples(`
  metalhost apply -f disk.yaml
  metalhost get disk projects/p/disks/data -o yaml > disk.yaml
  metalhost apply --kind disk -f disk.yaml
  metalhost apply --kind disk --parent projects/p -f new-disk.yaml`),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(file) == "" {
				return refuse("a file is required: pass -f FILE (or -f - for standard input)")
			}
			raw, err := readManifest(cmd, file)
			if err != nil {
				return err
			}
			man, err := parseManifest(raw, kind, parent)
			if err != nil {
				return err
			}
			cc, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			man.parent = cc.projectName(man.parent)
			res, fields, err := man.resource()
			if err != nil {
				return err
			}
			client, err := cc.storageClient()
			if err != nil {
				return err
			}
			if stringSubField(res.ProtoReflect(), "name") != "" {
				if key != "" {
					return refuse("--idempotency-key is for a new %s, and this file has a name, so it changes one that exists", man.kind.word)
				}
				return applyUpdate(cmd, cc, client, man, res, fields)
			}
			return applyCreate(cmd, cc, client, man, res, fields, strings.TrimSpace(key))
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "YAML or JSON file; - for standard input")
	cmd.Flags().StringVar(&kind, "kind", "", "disk or backup-schedule, for a file that has only the fields of the resource")
	cmd.Flags().StringVar(&parent, "parent", "", "project to create the resource in, such as projects/p")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "key of this create: a run with a key used before creates nothing new")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func readManifest(cmd *cobra.Command, file string) ([]byte, error) {
	if file == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(file)
}

// parseManifest reads a file that has one document: an envelope, or with a kind from the command
// line also the resource alone.
func parseManifest(raw []byte, kind, parent string) (*applyManifest, error) {
	doc, err := oneDocument(raw)
	if err != nil {
		return nil, err
	}
	given := kind
	if spec, enveloped := doc["spec"]; enveloped || kind == "" {
		for _, field := range slices.Sorted(maps.Keys(doc)) {
			switch field {
			case "kind", "parent", "spec", "apiVersion":
			default:
				if kind == "" && !enveloped {
					return nil, refuse("the file has no \"spec\". If it has only the fields of the resource, pass --kind disk or --kind backup-schedule")
				}
				return nil, refuse("%q is not known beside \"spec\": the file may have kind, parent and spec, and the fields of the resource belong below spec", field)
			}
		}
		if given, err = agreed("kind", kind, doc["kind"], func(a, b string) bool { return kindKey(a) == kindKey(b) }); err != nil {
			return nil, err
		}
		if parent, err = agreed("parent", parent, doc["parent"], sameProject); err != nil {
			return nil, err
		}
		if given == "" {
			return nil, refuse("the file has no \"kind\"; want Disk or SnapshotSchedule")
		}
		k, err := findApplyKind(given)
		if err != nil {
			return nil, err
		}
		fields, ok := spec.(map[string]any)
		if !ok {
			return nil, refuse("the file has no fields below \"spec\"")
		}
		return &applyManifest{kind: k, parent: parent, spec: fields}, nil
	}
	k, err := findApplyKind(given)
	if err != nil {
		return nil, err
	}
	return &applyManifest{kind: k, parent: strings.TrimSpace(parent), spec: doc}, nil
}

// oneDocument decodes a file and refuses one with several documents: a part of a file must not pass
// for the whole.
func oneDocument(raw []byte) (map[string]any, error) {
	var docs []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, refuse("the file is not valid YAML or JSON: %s", strings.TrimPrefix(err.Error(), "yaml: "))
		}
		datesAsText(&node)
		var doc map[string]any
		if err := node.Decode(&doc); err != nil {
			return nil, refuse("the file does not have the fields of a resource: %s", strings.TrimPrefix(err.Error(), "yaml: "))
		}
		if len(doc) > 0 {
			docs = append(docs, doc)
		}
	}
	switch len(docs) {
	case 0:
		return nil, refuse("the file is empty")
	case 1:
		return docs[0], nil
	}
	return nil, refuse("the file has %d documents, and nothing was sent. Apply takes one: put each into a file of its own", len(docs))
}

// datesAsText keeps a label such as "until: 2027-01-31" as it was written.
func datesAsText(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!timestamp" {
		n.Tag = "!!str"
	}
	for _, child := range n.Content {
		datesAsText(child)
	}
}

// sameProject compares two names of a project, of which either can be without its organization.
func sameProject(a, b string) bool {
	if strings.HasPrefix(a, "organizations/") && strings.HasPrefix(b, "organizations/") {
		return a == b
	}
	return lastSegment(a) == lastSegment(b)
}

// agreed is the value that a flag and the file give, which must not differ.
func agreed(what, fromFlag string, inFile any, same func(a, b string) bool) (string, error) {
	fromFlag = strings.TrimSpace(fromFlag)
	if inFile == nil {
		return fromFlag, nil
	}
	text, ok := inFile.(string)
	if !ok {
		return "", refuse("%q in the file must be text", what)
	}
	text = strings.TrimSpace(text)
	if text != "" && fromFlag != "" && !same(text, fromFlag) {
		return "", refuse("--%s says %s, and the file says %s; nothing was sent", what, fromFlag, text)
	}
	if strings.HasPrefix(text, "organizations/") {
		return text, nil // the whole name of the same project
	}
	return cmp.Or(fromFlag, text), nil
}

func kindKey(kind string) string {
	return strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(kind)))
}

func findApplyKind(kind string) (*applyKind, error) {
	key := kindKey(kind)
	for _, k := range applyKinds {
		if slices.Contains(k.kinds, key) {
			return k, nil
		}
	}
	switch key {
	case "vm", "vms", "virtualmachine", "virtualmachines":
		return nil, refuse("to create a VM from a file, use `metalhost vm apply -f FILE`")
	}
	return nil, refuse("apply does not know the kind %q. It takes Disk and SnapshotSchedule (backup-schedule). Other resources have their own commands: see `metalhost --help`", kind)
}

// resource is the resource of the file and the fields the file gives, by their API names. A field
// that is given empty counts: that is how it is cleared.
func (m *applyManifest) resource() (proto.Message, []protoreflect.FieldDescriptor, error) {
	res := m.kind.empty()
	known := res.ProtoReflect().Descriptor().Fields()
	var fields []protoreflect.FieldDescriptor
	for _, key := range slices.Sorted(maps.Keys(m.spec)) {
		fd := known.ByJSONName(key)
		if fd == nil {
			fd = known.ByTextName(key)
		}
		if fd == nil {
			return nil, nil, refuse("a %s has no field %q", m.kind.word, key)
		}
		if slices.Contains(fields, fd) {
			return nil, nil, refuse("the file has %s twice, as %s and as %s", fd.JSONName(), fd.JSONName(), fd.TextName())
		}
		fields = append(fields, fd)
	}
	encoded, err := json.Marshal(m.spec)
	if err != nil {
		return nil, nil, refuse("the fields of the file cannot be read: %v", err)
	}
	if err := protojson.Unmarshal(encoded, res); err != nil {
		// One at a time, so that the message can name the field.
		for _, key := range slices.Sorted(maps.Keys(m.spec)) {
			one, _ := json.Marshal(map[string]any{key: m.spec[key]})
			if protojson.Unmarshal(one, m.kind.empty()) != nil {
				return nil, nil, refuse("the value of %s does not fit; want %s", key, wantedValue(cmp.Or(known.ByJSONName(key), known.ByTextName(key))))
			}
		}
		return nil, nil, refuse("the fields of the file cannot be read: %v", err)
	}
	return res, fields, nil
}

// wantedValue says in words what a field takes.
func wantedValue(fd protoreflect.FieldDescriptor) string {
	switch {
	case fd.IsMap():
		return "names with text values, in quotes if they look like a number, a yes or a no"
	case fd.Kind() == protoreflect.BoolKind:
		return "true or false"
	case fd.Kind() == protoreflect.StringKind:
		return "text, in quotes if it looks like a number, a yes or a no"
	}
	return "a whole number"
}

func applyCreate(cmd *cobra.Command, cc *commandContext, client storagev1connect.StorageServiceClient, man *applyManifest, res proto.Message, fields []protoreflect.FieldDescriptor, key string) error {
	m := res.ProtoReflect()
	project := man.parent
	for _, other := range []string{cc.projectName(cc.root.project), cc.projectName(stringSubField(m, "project_name"))} {
		if project != "" && other != "" && !sameProject(project, other) {
			return refuse("the project is given twice, as %s and as %s; nothing was sent", project, other)
		}
		project = cmp.Or(project, other)
	}
	project, err := requireProject(cc, project)
	if err != nil {
		return err
	}
	var status []string
	for _, fd := range fields {
		if slices.Contains(man.kind.status, string(fd.Name())) {
			status = append(status, fd.JSONName())
			m.Clear(fd)
		}
	}
	sayNotTaken(cmd, status)
	for name, value := range man.kind.defaults {
		fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
		if !slices.Contains(fields, fd) {
			m.Set(fd, protoreflect.ValueOf(value))
		}
	}
	key = retryKey(cmd, key, "create")
	made, err := man.kind.create(cmd.Context(), client, project, res, key)
	if err != nil {
		return unknownWithKey(err, "the "+man.kind.word+" was created", key)
	}
	return cc.write(made)
}

func applyUpdate(cmd *cobra.Command, cc *commandContext, client storagev1connect.StorageServiceClient, man *applyManifest, res proto.Message, fields []protoreflect.FieldDescriptor) error {
	kind, name := man.kind, stringSubField(res.ProtoReflect(), "name")
	project, id, ok := strings.Cut(name, "/"+kind.collection+"/")
	if !ok || project == "" || id == "" {
		return refuse("%q is not the name of a %s; want projects/PROJECT/%s/ID. To create a %s, leave out \"name\"", name, kind.word, kind.collection, kind.word)
	}
	if man.parent != "" && !sameProject(man.parent, project) {
		return refuse("%s is not in %s; nothing was sent", name, man.parent)
	}
	current, err := kind.read(cmd, client, name)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return &exitError{code: exitNotFound, cause: err, message: fmt.Sprintf(
			"there is no %s %s. To create a %s, leave out \"name\"", kind.word, name, kind.word)}
	}
	if err != nil {
		return err
	}

	var change, fixed, status []string
	mask := &fieldmaskpb.FieldMask{}
	changes := kind.empty()
	changes.ProtoReflect().Set(changes.ProtoReflect().Descriptor().Fields().ByName("name"), protoreflect.ValueOfString(name))
	for _, fd := range fields {
		if res.ProtoReflect().Get(fd).Equal(current.ProtoReflect().Get(fd)) {
			continue
		}
		switch field := string(fd.Name()); {
		case slices.Contains(kind.mutable, field):
			change = append(change, fd.JSONName())
			mask.Paths = append(mask.Paths, field)
			if res.ProtoReflect().Has(fd) { // else it is to be cleared
				changes.ProtoReflect().Set(fd, res.ProtoReflect().Get(fd))
			}
		case slices.Contains(kind.status, field):
			status = append(status, fd.JSONName())
		default:
			text := fd.JSONName()
			if other := kind.elsewise[field]; other != "" {
				text += " (use `" + other + "`)"
			}
			fixed = append(fixed, text)
		}
	}
	if len(fixed) > 0 {
		return refuse("nothing was changed: apply cannot change %s of a %s", strings.Join(fixed, ", "), kind.word)
	}
	sayNotTaken(cmd, status)
	if len(change) == 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "Nothing to change: %s is as the file says.\n", name)
		return cc.write(kind.answer(current))
	}
	changed, err := kind.update(cmd.Context(), client, changes, mask)
	if err != nil {
		return unknownOr(err, strings.Join(change, ", ")+" of "+name+" was changed", "metalhost "+checkCommand(kind, name))
	}
	return cc.write(changed)
}

// sayNotTaken names the fields of the file that only report how the resource is, such as its state.
func sayNotTaken(cmd *cobra.Command, fields []string) {
	if len(fields) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "Not taken from the file, because Metalhost sets it: %s.\n", strings.Join(fields, ", "))
	}
}

// checkCommand shows what a resource is like now.
func checkCommand(kind *applyKind, name string) string {
	if kind.word == "disk" {
		return "get disk " + name
	}
	return kind.word + " list"
}
