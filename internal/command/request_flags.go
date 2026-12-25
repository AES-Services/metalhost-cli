package command

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// A request command sends one API request. Its flags are made from the fields of that request, so a
// change that is a name and a number needs no JSON file; --file takes the whole request, for the
// fields that are lists of structures.

// requestFlagNames are the flags whose name is not that of the field.
var requestFlagNames = map[string]string{
	"target_vm": "vm", "vm_name": "vm", "vpc_name": "vpc", "datacenter_name": "datacenter",
	"network_name": "network", "public_ip_name": "public-ip", "subnet_name": "subnet",
	"disk_name": "disk", "billing_account_name": "billing-account", "load_balancer_name": "load-balancer",
	"destination_name": "destination", "endpoint_url": "url", "new_size_gib": "size-gib",
	"replacement_default_public_ip_name": "replacement-public-ip", "custom_dns_ipv4": "dns",
	"backend_interface_ids": "backend-interface", "metric_ids": "metric", "permissions": "permission",
	"event_types": "event", "expires_at_unix": "expires-at", "start_time_unix": "from", "end_time_unix": "to",
	"quota_key": "quota",
}

// fieldsWithoutFlag are given another way: the scope by the global flags, pages by the page flags. A
// secret on the command line stays in the shell's history, so it goes into the request file.
var fieldsWithoutFlag = map[string]bool{
	"project_name": true, "organization_name": true, "page_size": true, "page_token": true,
	"webhook_url": true, "assertion": true, "policy_schema_version": true,
}

var requestFlagHelp = map[string]string{
	"name":                   "which one, as the list shows it",
	"vm":                     "VM: its hostname, ID or whole name",
	"vpc":                    "VPC: its display name, ID or whole name",
	"subnet":                 "subnet: its display name, ID or whole name",
	"network":                "network: its display name, ID or whole name",
	"public-ip":              "public IP: its address, display name or whole name",
	"replacement-public-ip":  "public IP that becomes the main one of the VM",
	"security-group":         "security group: its display name, ID or whole name",
	"load-balancer":          "load balancer: its display name, ID or whole name",
	"service-account":        "service account: its display name, ID or whole name",
	"destination":            "alert destination: its display name, ID or whole name",
	"disk":                   "disk: its display name, ID or whole name",
	"billing-account":        "billing account",
	"datacenter":             "datacenter (for a change, defaults to --region or the profile's)",
	"display-name":           "the name people see",
	"ipv4-range":             "private IPv4 range, such as 10.20.0.0/20",
	"dns":                    "DNS server for the VMs of the subnet (repeatable)",
	"private-ipv4":           "private address of the VM (defaults to its main one)",
	"interface-id":           "network interface (defaults to the VM's only one)",
	"backend-interface":      "network interface that receives the traffic (repeatable)",
	"dedicated":              "give the address a private address of its own on the VM",
	"keep":                   "keep the address reserved for you; it goes on being billed",
	"release":                "give the address up, also when it was reserved",
	"make-main":              "make it the main address of the VM",
	"permission":             `permission (repeatable); "metalhost automation capabilities" lists them`,
	"event":                  "event type (repeatable)",
	"expires-at":             "when it expires: a date, or 2027-01-31T12:00:00Z",
	"from":                   "start: a date, or 2027-01-31T12:00:00Z",
	"to":                     "end: a date, or 2027-01-31T12:00:00Z",
	"request-id":             "UUID of the change; give the same one to retry it without doing it twice",
	"idempotency-key":        "key of the request; give the same one to retry it without doing it twice",
	"expected-version":       "change it only if this is still its version (defaults to the current one)",
	"expected-generation":    "change it only if this is still its generation (defaults to the current one)",
	"etag":                   "change it only if this is still its etag (defaults to the current one)",
	"url":                    "address that receives the events",
	"quota":                  "which quota",
	"reason":                 "why you need it",
	"principal":              "who, such as users/ID",
	"vcpus":                  "vCPUs",
	"ram-gib":                "memory in GiB",
	"size-gib":               "size in GiB",
	"include-load-balancers": "also list the addresses of load balancers",
	"drain-timeout-seconds":  "how long open connections may finish when a backend is taken out",
}

// requestFlag is one flag that fills one field of the request.
type requestFlag struct {
	name  string
	field protoreflect.FieldDescriptor

	text   string
	number int64
	on     bool
	list   []string
}

func flagNameOf(fd protoreflect.FieldDescriptor) string {
	if name, ok := requestFlagNames[string(fd.Name())]; ok {
		return name
	}
	return strings.ReplaceAll(string(fd.Name()), "_", "-")
}

// addRequestFlags adds a flag for every field of the request that fits in one.
func addRequestFlags(cmd *cobra.Command, md protoreflect.MethodDescriptor) []*requestFlag {
	var flags []*requestFlag
	fields := md.Input().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		name := flagNameOf(fd)
		if fieldsWithoutFlag[string(fd.Name())] || fd.IsMap() || fd.Message() != nil {
			continue
		}
		if string(fd.Name()) == "to_value" {
			requestQuotaTo(cmd, &flags, fd)
			continue
		}
		help := requestFlagHelp[name]
		if help == "" {
			help = strings.ReplaceAll(name, "-", " ")
		}
		f := &requestFlag{name: name, field: fd}
		switch {
		case fd.IsList() && fd.Kind() == protoreflect.StringKind:
			cmd.Flags().StringArrayVar(&f.list, name, nil, help)
		case fd.IsList():
			continue
		case fd.Kind() == protoreflect.StringKind, isUnixField(fd):
			cmd.Flags().StringVar(&f.text, name, "", help)
		case fd.Kind() == protoreflect.EnumKind:
			cmd.Flags().StringVar(&f.text, name, "", help+": "+strings.Join(enumTexts(fd.Enum()), ", "))
		case fd.Kind() == protoreflect.BoolKind:
			cmd.Flags().BoolVar(&f.on, name, false, help)
		case fd.Kind() == protoreflect.Int32Kind, fd.Kind() == protoreflect.Int64Kind:
			cmd.Flags().Int64Var(&f.number, name, 0, help)
		default:
			continue
		}
		flags = append(flags, f)
	}
	return flags
}

// requestQuotaTo keeps --to for a number where other requests use it for a time.
func requestQuotaTo(cmd *cobra.Command, flags *[]*requestFlag, fd protoreflect.FieldDescriptor) {
	f := &requestFlag{name: "to", field: fd}
	cmd.Flags().Int64Var(&f.number, f.name, 0, "the limit you ask for")
	*flags = append(*flags, f)
}

func isUnixField(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.Int64Kind && strings.HasSuffix(string(fd.Name()), "_unix")
}

// enumTexts are the values of an enum the way tables print them.
func enumTexts(enum protoreflect.EnumDescriptor) []string {
	var texts []string
	prefix := enumPrefix(enum)
	for i := 0; i < enum.Values().Len(); i++ {
		if v := enum.Values().Get(i); v.Number() != 0 {
			texts = append(texts, strings.TrimPrefix(string(v.Name()), prefix))
		}
	}
	return texts
}

// enumPrefix is what the names of all values of an enum begin with, up to an underscore.
func enumPrefix(enum protoreflect.EnumDescriptor) string {
	zero := string(enum.Values().Get(0).Name())
	return strings.TrimSuffix(zero, "UNSPECIFIED")
}

// value is what the flag says, as a value of its field.
func (f *requestFlag) value(input *dynamicpb.Message) (protoreflect.Value, error) {
	fd := f.field
	switch {
	case fd.IsList():
		list := input.NewField(fd)
		for _, text := range f.list {
			list.List().Append(protoreflect.ValueOfString(text))
		}
		return list, nil
	case isUnixField(fd):
		unix, err := unixTime(f.text)
		if err != nil {
			return protoreflect.Value{}, refuse("--%s: %v", f.name, err)
		}
		return protoreflect.ValueOfInt64(unix), nil
	case fd.Kind() == protoreflect.EnumKind:
		values := fd.Enum().Values()
		for i := 0; i < values.Len(); i++ {
			name := string(values.Get(i).Name())
			if strings.EqualFold(name, f.text) || strings.EqualFold(strings.TrimPrefix(name, enumPrefix(fd.Enum())), f.text) {
				return protoreflect.ValueOfEnum(values.Get(i).Number()), nil
			}
		}
		return protoreflect.Value{}, refuse("--%s is one of %s, not %q", f.name, strings.Join(enumTexts(fd.Enum()), ", "), f.text)
	case fd.Kind() == protoreflect.BoolKind:
		return protoreflect.ValueOfBool(f.on), nil
	case fd.Kind() == protoreflect.Int32Kind:
		if int64(int32(f.number)) != f.number {
			return protoreflect.Value{}, refuse("--%s is too large", f.name)
		}
		return protoreflect.ValueOfInt32(int32(f.number)), nil
	case fd.Kind() == protoreflect.Int64Kind:
		return protoreflect.ValueOfInt64(f.number), nil
	}
	return protoreflect.ValueOfString(f.text), nil
}

// words are the flag as a person would type it, with the value that the request has.
func (f *requestFlag) words(input *dynamicpb.Message) []string {
	v, name := input.Get(f.field), "--"+f.name
	switch {
	case f.field.IsList():
		var words []string
		for i := 0; i < v.List().Len(); i++ {
			words = append(words, name, shellWord(v.List().Get(i).String()))
		}
		if len(words) == 0 {
			words = []string{name, "''"}
		}
		return words
	case f.field.Kind() == protoreflect.BoolKind:
		return []string{fmt.Sprintf("%s=%t", name, v.Bool())}
	case f.field.Kind() == protoreflect.EnumKind:
		if value := f.field.Enum().Values().ByNumber(v.Enum()); value != nil {
			return []string{name, strings.TrimPrefix(string(value.Name()), enumPrefix(f.field.Enum()))}
		}
	}
	return []string{name, shellWord(fmt.Sprint(v.Interface()))}
}

// flagWords are a flag that is set, as a person would type it.
func flagWords(f *pflag.Flag) []string {
	name := "--" + f.Name
	if list, ok := f.Value.(pflag.SliceValue); ok {
		var words []string
		for _, text := range list.GetSlice() {
			words = append(words, name, shellWord(text))
		}
		return words
	}
	if f.Value.Type() == "bool" {
		if f.Value.String() == "true" {
			return []string{name}
		}
		return []string{name + "=" + f.Value.String()}
	}
	return []string{name, shellWord(f.Value.String())}
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// shellWord quotes text for a shell where that is needed.
func shellWord(text string) string {
	if plainWord.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// unixTime reads a date, a time with its zone, or seconds since 1970.
func unixTime(text string) (int64, error) {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return n, nil
	}
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, text); err == nil {
			return t.Unix(), nil
		}
	}
	return 0, fmt.Errorf("%q is not a time; write 2027-01-31 or 2027-01-31T12:00:00Z", text)
}

// fillFromFlags puts the flags that were given into the request. A flag that contradicts the file is
// refused: whichever of the two won, the other would be ignored without a word.
func fillFromFlags(cmd *cobra.Command, input *dynamicpb.Message, flags []*requestFlag, inFile map[string]bool) error {
	for _, f := range flags {
		if !cmd.Flags().Changed(f.name) {
			continue
		}
		v, err := f.value(input)
		if err != nil {
			return err
		}
		if inFile[string(f.field.Name())] && !input.Get(f.field).Equal(v) && !isLeaseAddress(f.field, input) {
			return refuse("--%s says something else than %s in the file; give it once", f.name, f.field.JSONName())
		}
		input.Set(f.field, v)
	}
	return nil
}

// isLeaseAddress reports whether the file says an address where the API takes the ID of its lease.
// The command of a retry has that ID, and the file is still the same.
func isLeaseAddress(fd protoreflect.FieldDescriptor, input *dynamicpb.Message) bool {
	if fd.Name() != "lease_id" {
		return false
	}
	_, err := netip.ParseAddr(input.Get(fd).String())
	return err == nil
}

// leftOut reports whether a field that identifies the request or its place is empty. That is how the
// template in the help writes a field that is not used, and an unset variable makes it too, so it is
// the same as leaving the field out. Anywhere else an empty value can mean to clear something.
func leftOut(input *dynamicpb.Message, field string) bool {
	switch field {
	case "request_id", "idempotency_key", "id", "project_name", "organization_name", "datacenter_name", "billing_account_name":
		return stringSubField(input, field) == ""
	}
	return false
}

// fillScope sets a scope field from the profile, or from a global flag, which the file must not
// contradict.
func fillScope(input *dynamicpb.Message, field, value, flag string, flagSet, inFile bool) error {
	fd := input.Descriptor().Fields().ByName(protoreflect.Name(field))
	if fd == nil || fd.Kind() != protoreflect.StringKind || value == "" {
		return nil
	}
	if inFile {
		if flagSet && !sameProject(input.Get(fd).String(), value) {
			return refuse("--%s says something else than %s in the file; give it once", flag, fd.JSONName())
		}
		return nil
	}
	if input.Get(fd).String() == "" {
		input.Set(fd, protoreflect.ValueOfString(value))
	}
	return nil
}

// decodeRequest reads the JSON of a request and reports which fields it has. A field that is there
// with an empty value counts: `"rules": []` means no rules, and no "rules" means nothing about them.
func decodeRequest(raw []byte, input *dynamicpb.Message) (map[string]bool, error) {
	if err := protojson.Unmarshal(raw, input); err != nil {
		// The library varies its spaces so that nobody compares the text.
		reason := strings.Join(strings.Fields(strings.TrimPrefix(strings.ReplaceAll(err.Error(), "\u00a0", " "), "proto:")), " ")
		return nil, refuse("the request is not right: %s.\nIt can have: %s", reason, strings.Join(jsonFields(input.Descriptor()), ", "))
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, refuse("the request is not a JSON object: %v", err)
	}
	given := map[string]bool{}
	fields := input.Descriptor().Fields()
	for key := range keys {
		fd := fields.ByJSONName(key)
		if fd == nil {
			fd = fields.ByName(protoreflect.Name(key))
		}
		if fd != nil && !leftOut(input, string(fd.Name())) {
			given[string(fd.Name())] = true
		}
	}
	return given, nil
}

func jsonFields(desc protoreflect.MessageDescriptor) []string {
	var names []string
	for i := 0; i < desc.Fields().Len(); i++ {
		names = append(names, desc.Fields().Get(i).JSONName())
	}
	sort.Strings(names)
	return names
}

// requestTemplate is the request as JSON with every field, for help. Structures are written out two
// levels deep.
func requestTemplate(desc protoreflect.MessageDescriptor, indent string, depth int) string {
	var b strings.Builder
	b.WriteString("{\n")
	fields := desc.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		var value string
		switch {
		case fd.IsMap():
			value = `{"key": "value"}`
		case fd.Message() != nil && fd.Message().FullName() == "google.protobuf.Timestamp":
			value = `"2027-01-31T12:00:00Z"`
		case fd.Message() != nil && depth > 0:
			value = requestTemplate(fd.Message(), indent+"  ", depth-1)
		case fd.Message() != nil:
			value = "{}"
		case fd.Kind() == protoreflect.EnumKind:
			value = `"` + string(fd.Enum().Values().Get(min(1, fd.Enum().Values().Len()-1)).Name()) + `"`
		case fd.Kind() == protoreflect.BoolKind:
			value = "false"
		case fd.Kind() == protoreflect.StringKind:
			value = `""`
		default:
			value = "0"
		}
		if fd.IsList() {
			value = "[" + value + "]"
		}
		fmt.Fprintf(&b, "%s  %q: %s", indent, fd.JSONName(), value)
		if i < fields.Len()-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString(indent + "}")
	return b.String()
}
