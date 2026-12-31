package output

import (
	"fmt"
	"io"
	"math/big"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// displayWidth returns the number of terminal columns a string occupies. It counts runes
// (so multibyte UTF-8 like "·" counts as one) and skips zero-width combining marks. Wide
// CJK/emoji runes are not double-counted here — that's a rare case for our resource data.
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		w++
	}
	return w
}

// renderTable turns an API response into a human-readable table. List responses
// (a single repeated message field, e.g. virtual_machines) render as a columnar
// table; single resources render as an aligned key/value block. Everything is
// driven by protoreflect so new resources work without bespoke code.
func renderTable(w io.Writer, value any) error {
	msg, ok := value.(proto.Message)
	if !ok {
		_, err := fmt.Fprintln(w, value)
		return err
	}
	m, operation := unwrapResource(msg.ProtoReflect())
	color := colorEnabled(w)
	if operation != "" {
		// Last, after whatever the resource prints: it is what "ops wait" and "ops get" take.
		last := [2]string{"operation", operation}
		if len(populatedRepeatedMessageFields(m)) == 0 {
			return printPairs(w, append(flatten(m, ""), last), color)
		}
		if err := renderMessage(w, m, color); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		return printPairs(w, [][2]string{last}, color)
	}
	return renderMessage(w, m, color)
}

func renderMessage(w io.Writer, m protoreflect.Message, color bool) error {

	// A resource (an order and its lines), and a response that bundles a primary resource
	// (singular message field) with one or more sub-collections (repeated message fields) — e.g.
	// GetTicketResponse{ticket, messages} — render as the record plus titled sub-tables, not as a
	// bare list of the sub-collection.
	subs := populatedRepeatedMessageFields(m)
	getsOne := strings.HasPrefix(string(m.Descriptor().Name()), "Get") // an incident without transitions is no empty list
	if isResource(m) || (len(subs) > 0 || getsOne) && hasSingularMessageField(m) {
		return renderComposite(w, m, subs, color)
	}
	if listFD, ok := primaryListField(m); ok {
		return renderList(w, m, listFD, color)
	}
	if name := string(m.Descriptor().Name()); isEmpty(m) && !isResource(m) && !getsOne && !strings.HasPrefix(name, "List") {
		_, err := fmt.Fprintln(w, "Done.") // the answer to a change that has nothing to tell
		return err
	}
	return renderRecord(w, m, color)
}

func isEmpty(m protoreflect.Message) bool {
	empty := true
	m.Range(func(protoreflect.FieldDescriptor, protoreflect.Value) bool {
		empty = false
		return false
	})
	return empty
}

// unwrapResource returns the resource of a response that holds nothing else but the name of an
// operation, so that a security group reads the same, rules included, whichever command printed it.
func unwrapResource(m protoreflect.Message) (resource protoreflect.Message, operation string) {
	if isResource(m) {
		return m, ""
	}
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		switch {
		case fd.Name() == "operation_name" && fd.Kind() == protoreflect.StringKind:
			operation = m.Get(fd).String()
		case resource == nil && fd.Kind() == protoreflect.MessageKind && !fd.IsList() && !fd.IsMap() && m.Has(fd):
			resource = m.Get(fd).Message()
		default:
			return m, ""
		}
	}
	if resource == nil {
		return m, ""
	}
	return resource, operation
}

// isResource reports whether m is a resource itself rather than an RPC's response envelope. Only a
// response can be a page of results, so a resource's repeated fields are always parts of it.
func isResource(m protoreflect.Message) bool {
	return !strings.HasSuffix(string(m.Descriptor().Name()), "Response")
}

// hasSingularMessageField reports whether m has a non-repeated message field (the "primary
// resource" in a get-one response envelope).
func hasSingularMessageField(m protoreflect.Message) bool {
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.Kind() == protoreflect.MessageKind && !fd.IsList() && !fd.IsMap() && m.Has(fd) {
			return true
		}
	}
	return false
}

// populatedRepeatedMessageFields returns the non-empty repeated message fields of m, in
// declaration order.
func populatedRepeatedMessageFields(m protoreflect.Message) []protoreflect.FieldDescriptor {
	var out []protoreflect.FieldDescriptor
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.IsList() && fd.Kind() == protoreflect.MessageKind && m.Get(fd).List().Len() > 0 {
			out = append(out, fd)
		}
	}
	return out
}

// renderComposite prints the scalar/singular-message fields of m as a record, then each
// repeated-message sub-collection as its own titled table.
func renderComposite(w io.Writer, m protoreflect.Message, subs []protoreflect.FieldDescriptor, color bool) error {
	var pairs [][2]string
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !shown(m, fd) {
			continue
		}
		if fd.IsList() && fd.Kind() == protoreflect.MessageKind {
			continue // rendered as a sub-table below
		}
		pairs = append(pairs, flattenField(m, fd, "")...)
	}
	if err := printPairs(w, pairs, color); err != nil {
		return err
	}
	for _, fd := range subs {
		if _, err := fmt.Fprintf(w, "\n%s:\n", strings.ToUpper(spaceWords(string(fd.Name())))); err != nil {
			return err
		}
		if err := renderItemsTable(w, fd.Message(), m.Get(fd).List(), color); err != nil {
			return err
		}
	}
	return nil
}

// primaryListField finds the repeated message field that represents the page of
// results (list RPCs have exactly one). When several exist we prefer a populated
// one so an empty optional repeated field doesn't win.
func primaryListField(m protoreflect.Message) (protoreflect.FieldDescriptor, bool) {
	fields := m.Descriptor().Fields()
	var candidate protoreflect.FieldDescriptor
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.IsList() && fd.Kind() == protoreflect.MessageKind {
			if m.Get(fd).List().Len() > 0 {
				return fd, true
			}
			if candidate == nil {
				candidate = fd
			}
		}
	}
	if candidate != nil {
		return candidate, true
	}
	return nil, false
}

func renderList(w io.Writer, m protoreflect.Message, listFD protoreflect.FieldDescriptor, color bool) error {
	list := m.Get(listFD).List()
	if list.Len() == 0 {
		title, ok := listTitles[listFD.Message().FullName()]
		if !ok {
			title = spaceWords(string(listFD.Name()))
		}
		_, err := fmt.Fprintf(w, "No %s found.\n", title)
		return err
	}

	if err := renderItemsTable(w, listFD.Message(), list, color); err != nil {
		return err
	}

	return writeMoreResults(w, stringField(m, "next_page_token"))
}

// writeMoreResults says how to read the next page, when there is one.
func writeMoreResults(w io.Writer, nextPageToken string) error {
	if nextPageToken == "" {
		return nil
	}
	_, err := fmt.Fprintf(w, "\nMore results available — re-run with --page-token %s (or --all).\n", nextPageToken)
	return err
}

// WriteRows prints a page of results whose columns the caller worked out, for resources whose
// useful values sit too deep for the generic table. A column named STATE is colored.
func WriteRows(w io.Writer, headers []string, rows [][]string, nextPageToken string) error {
	stateCol := -1
	for i, h := range headers {
		if isStateKey(h) {
			stateCol = i
		}
	}
	if err := writeColumns(w, headers, rows, stateCol, colorEnabled(w)); err != nil {
		return err
	}
	return writeMoreResults(w, nextPageToken)
}

// WritePairs prints aligned "label: value" lines.
func WritePairs(w io.Writer, pairs [][2]string) error { return printPairs(w, pairs, false) }

// Money formats minor units (cents) the way every table shows them.
func Money(minor int64, currency string) string { return formatMinor(minor, currency) }

// Age formats a Unix time for an AGE column, whose header already says that it is past.
func Age(unix int64) string { return strings.TrimSuffix(When(unix), agoSuffix) }

// EnumName is an enum value the way every table shows it: IN_STOCK for STOCK_STATE_IN_STOCK.
func EnumName(v protoreflect.Enum) string {
	if ev := v.Descriptor().Values().ByNumber(v.Number()); ev != nil {
		return trimEnumPrefix(string(v.Descriptor().Name()), string(ev.Name()))
	}
	return fmt.Sprintf("%d", v.Number())
}

// renderItemsTable renders a repeated message field as an aligned table.
func renderItemsTable(w io.Writer, itemDesc protoreflect.MessageDescriptor, list protoreflect.List, color bool) error {
	cols := selectColumns(itemDesc)

	rows := make([][]string, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		item := list.Get(i).Message()
		row := make([]string, len(cols))
		for c, col := range cols {
			row[c] = col.value(item)
		}
		rows = append(rows, row)
	}

	cols, rows = dropEmptyColumns(cols, rows)
	headers := make([]string, len(cols))
	for i, col := range cols {
		headers[i] = col.header()
	}
	return writeColumns(w, headers, rows, stateColumnIndex(cols), color)
}

// dropEmptyColumns leaves out the columns that say nothing about any row, such as the GPU of VMs
// without one. The first column always stays.
func dropEmptyColumns(cols []column, rows [][]string) ([]column, [][]string) {
	var keep []int
	for c := range cols {
		for _, row := range rows {
			if c == 0 || row[c] != "" {
				keep = append(keep, c)
				break
			}
		}
	}
	if len(keep) == len(cols) {
		return cols, rows
	}
	keptCols := make([]column, len(keep))
	keptRows := make([][]string, len(rows))
	for i, c := range keep {
		keptCols[i] = cols[c]
		for r, row := range rows {
			keptRows[r] = append(keptRows[r], row[c])
		}
	}
	return keptCols, keptRows
}

// defaultText is what a field of a list means when the API leaves it out.
var defaultText = map[protoreflect.FullName]string{
	"metalhost.network.v1.FirewallRule.action":         "allow",
	"metalhost.network.v1.FirewallRule.sources":        "any",
	"metalhost.network.v1.SecurityGroupRule.action":    "allow",
	"metalhost.network.v1.SecurityGroupRule.direction": "ingress",
	"metalhost.network.v1.FirewallRule.direction":      "ingress",
}

// renderRecord prints a single resource as aligned key: value lines, recursing
// one level into nested messages with dotted keys.
func renderRecord(w io.Writer, m protoreflect.Message, color bool) error {
	return printPairs(w, flatten(m, ""), color)
}

// printPairs writes aligned "key: value" lines, coloring state-like values.
func printPairs(w io.Writer, pairs [][2]string, color bool) error {
	if len(pairs) == 0 {
		_, err := fmt.Fprintln(w, "(empty)")
		return err
	}
	keyWidth := 0
	for _, p := range pairs {
		keyWidth = max(keyWidth, len(p[0]+":"))
	}
	for _, p := range pairs {
		val := p[1]
		if color && isStateKey(p[0]) {
			val = colorize(val)
		}
		if _, err := fmt.Fprintf(w, "%-*s  %s\n", keyWidth, p[0]+":", val); err != nil {
			return err
		}
	}
	return nil
}

func flatten(m protoreflect.Message, prefix string) [][2]string {
	var out [][2]string
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !shown(m, fd) {
			continue
		}
		out = append(out, flattenField(m, fd, prefix)...)
	}
	return out
}

// shown reports whether a record has a line for the field. An empty wallet and a switch that is off
// are answers, not missing values, so they are shown although the API leaves them out.
func shown(m protoreflect.Message, fd protoreflect.FieldDescriptor) bool {
	if hiddenFields[fd.FullName()] {
		return false
	}
	return m.Has(fd) || zeroMatters(fd) && !hasSibling(m, fd, "_decimal")
}

// zeroMatters reports whether the zero value of a field says something: no money, or switched off.
func zeroMatters(fd protoreflect.FieldDescriptor) bool {
	if fd.HasPresence() || fd.IsList() || fd.IsMap() {
		return false
	}
	name := string(fd.Name())
	if fd.Kind() == protoreflect.BoolKind {
		return switches[name]
	}
	return fd.Kind() == protoreflect.Int64Kind && strings.HasSuffix(name, "_minor")
}

// hasSibling reports whether the message holds the same value under a longer name, as
// hourly_minor_decimal beside hourly_minor.
func hasSibling(m protoreflect.Message, fd protoreflect.FieldDescriptor, suffix string) bool {
	sibling := m.Descriptor().Fields().ByName(fd.Name() + protoreflect.Name(suffix))
	return sibling != nil && m.Has(sibling)
}

// switches are the yes/no fields that are worth a line when they are off.
var switches = map[string]bool{
	"enabled": true, "autorenew": true, "allow_ipv6_internet": true, "allow_outbound_internet": true,
	"main": true, "reserved": true, "mfa_enrolled": true, "require_mfa": true,
}

// hiddenFields are of no use to a reader of the table. JSON and YAML have them.
var hiddenFields = map[protoreflect.FullName]bool{
	"metalhost.ops.v1.Operation.temporal_workflow_id": true,
	"metalhost.ops.v1.Operation.temporal_run_id":      true,
	"metalhost.ops.v1.Operation.retry_limit":          true,
	"metalhost.ops.v1.Operation.retry_count_used":     true,
}

// flattenField flattens a single (set) field into key/value pairs, recursing one level into
// singular messages with dotted keys.
func flattenField(m protoreflect.Message, fd protoreflect.FieldDescriptor, prefix string) [][2]string {
	key := prefix + recordKey(fd)
	switch {
	case fd.IsList():
		return [][2]string{{key, listText(fd, m.Get(fd).List(), -1)}}
	case fd.IsMap():
		return mapPairs(key, fd, m.Get(fd).Map())
	case m.Has(fd) && strings.HasSuffix(string(fd.Name()), "_minor") && hasSibling(m, fd, "_decimal"):
		return nil // the exact amount has a line of its own
	case fd.Kind() == protoreflect.MessageKind && fd.Message().FullName() == "google.protobuf.Timestamp":
		return [][2]string{{key, formatTimestamp(m.Get(fd).Message())}}
	case fd.Kind() == protoreflect.MessageKind:
		return flatten(m.Get(fd).Message(), key+".")
	default:
		return [][2]string{{key, formatDetail(m, fd)}}
	}
}

// recordKey names a line of a record. Amounts and times are shown for people, so their names do not
// carry the unit of the API: balance for balance_minor, createTime for create_time_unix.
func recordKey(fd protoreflect.FieldDescriptor) string {
	key := jsonName(fd)
	switch name := string(fd.Name()); {
	case isExactMoney(fd):
		return strings.TrimSuffix(key, "MinorDecimal")
	case strings.HasSuffix(name, "_minor"):
		return strings.TrimSuffix(key, "Minor")
	case isTimeField(fd):
		return strings.TrimSuffix(key, "Unix")
	}
	return key
}

// operationFacts are what the metadata of an operation says about the thing it works on. The rest is
// how the service does it; JSON and YAML have it.
var operationFacts = map[string]bool{
	"display_name_snapshot": true, "resource_name": true, "virtual_machine_name": true,
	"project_name": true, "datacenter_name": true, "cancellation_reason": true, "stage": true,
}

// mapPairs is one line per entry, sorted: labels.env for the label env.
func mapPairs(key string, fd protoreflect.FieldDescriptor, entries protoreflect.Map) [][2]string {
	var pairs [][2]string
	entries.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
		if fd.FullName() == "metalhost.ops.v1.Operation.metadata" && !operationFacts[k.String()] {
			return true
		}
		text := "{…}"
		if fd.MapValue().Kind() != protoreflect.MessageKind {
			text = formatScalar(fd.MapValue(), v)
		}
		pairs = append(pairs, [2]string{key + "." + k.String(), text})
		return true
	})
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
	return pairs
}

// listText is a repeated field on one line, at most limit entries of it when limit is not negative.
func listText(fd protoreflect.FieldDescriptor, list protoreflect.List, limit int) string {
	message := fd.Kind() == protoreflect.MessageKind
	var entry func(protoreflect.Message) string
	if message {
		if entry = entryTexts[fd.Message().FullName()]; entry == nil {
			return fmt.Sprint(list.Len())
		}
	}
	var texts []string
	for i := 0; i < list.Len(); i++ {
		if limit >= 0 && i == limit {
			texts = append(texts, fmt.Sprintf("+%d more", list.Len()-limit))
			break
		}
		if message {
			texts = append(texts, entry(list.Get(i).Message()))
		} else {
			texts = append(texts, formatScalar(fd, list.Get(i)))
		}
	}
	return strings.Join(texts, ", ")
}

// entryTexts says how one entry of a repeated message reads inside a line. Without a text here a
// cell holds the number of entries.
var entryTexts = map[protoreflect.FullName]func(protoreflect.Message) string{
	"metalhost.network.v1.PortMapping": func(m protoreflect.Message) string {
		return portText(intField(m, "port"), intField(m, "end_port"), enumOrString(m, "protocol"))
	},
	"metalhost.network.v1.LoadBalancerListener": func(m protoreflect.Message) string {
		text := portText(intField(m, "port"), 0, enumOrString(m, "protocol"))
		if backend := intField(m, "backend_port"); backend != 0 && backend != intField(m, "port") {
			text += fmt.Sprintf("→%d", backend)
		}
		return text
	},
	"metalhost.network.v1.VpcDatacenterMembership": func(m protoreflect.Message) string {
		return shortName(stringField(m, "datacenter_name"))
	},
	"metalhost.network.v1.VmNetworkAddress": func(m protoreflect.Message) string {
		return stringField(m, "address")
	},
}

// portText reads 443/tcp or 8000-8100/udp; a protocol without ports, as ping, is its name alone.
func portText(port, end int64, protocol string) string {
	protocol = strings.ToLower(protocol)
	switch {
	case port == 0 && protocol == "":
		return "all"
	case port == 0:
		return protocol
	}
	text := strconv.FormatInt(port, 10)
	if end != 0 && end != port {
		text += fmt.Sprintf("-%d", end)
	}
	if protocol != "" {
		text += "/" + protocol
	}
	return text
}

func intField(m protoreflect.Message, name string) int64 {
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil {
		return 0
	}
	switch fd.Kind() {
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		return m.Get(fd).Int()
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		return int64(m.Get(fd).Uint())
	}
	return 0
}

func enumOrString(m protoreflect.Message, name string) string {
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil || !m.Has(fd) {
		return ""
	}
	return formatScalar(fd, m.Get(fd))
}

// listColumns names the columns of the resources whose table the priority list below gets wrong.
// A VM's name is an id the customer never typed; the name they gave it is its hostname, so that
// comes first and the id stays beside it for the commands that take it. A dotted name reads a
// field of a nested message, and a text after = is the header.
var listColumns = map[protoreflect.FullName][]string{
	"metalhost.compute.v1.VirtualMachine": {
		"hostname", "name", "state", "datacenter_name", "vcpus", "ram_gib", "public_ipv4", "private_ipv4", "gpu_model", "gpu_count",
	},
	"metalhost.compute.v1.DeletedVirtualMachine": {
		"hostname", "name", "datacenter_name", "vcpus", "ram_gib", "create_time_unix=CREATED", "delete_time_unix", "spend_minor_decimal",
	},
	"metalhost.compute.v1.VMUtilization": {"virtual_machine_name=NAME", "cpu_pct", "mem_pct", "gpu_pct", "idle_days"},
	"metalhost.compute.v1.VmSnapshot": {
		"name", "display_name", "state", "source_vm=VM", "size_gib", "monthly_cost_minor_decimal=MONTHLY", "create_time_unix", "error_message=ERROR",
	},
	"metalhost.catalog.v1.Datacenter": {"name", "display_name", "state", "vm_install_iso_offered=VM_FROM_ISO"},
	"metalhost.storage.v1.Disk": {
		"name", "display_name", "state", "size_gib", "attached_vm=VM", "datacenter_name", "create_time_unix", "state_message=MESSAGE",
	},
	"metalhost.storage.v1.DiskSnapshot": {
		"name", "display_name", "state", "source_disk=DISK", "size_gib", "datacenter_name", "create_time_unix",
	},
	"metalhost.storage.v1.SnapshotSchedule": {
		"name", "display_name", "enabled", "cadence", "target", "retention_count=KEEP", "next_run_at_unix", "last_run_status", "last_run_error",
	},
	"metalhost.storage.v1.FileShare": {
		"name", "display_name", "state", "size_gib", "network_name=NETWORK", "datacenter_name", "create_time_unix",
	},
	"metalhost.network.v1.Network": {
		"name", "display_name", "state", "subnet_cidr_v4=IPV4_RANGE", "subnet_cidr_v6=IPV6_RANGE", "vpc_name=VPC", "datacenter_name", "create_time_unix",
	},
	"metalhost.network.v1.Vpc": {"name", "display_name", "datacenters", "create_time"},
	"metalhost.network.v1.VpcSubnet": {
		"name", "display_name", "ipv4_range", "ipv6_range", "datacenters", "create_time",
	},
	"metalhost.network.v1.PublicIp": {
		"ip_address", "name", "display_name", "state", "target_vm=VM", "target_lb=LOAD_BALANCER", "reserved", "datacenter_name",
	},
	"metalhost.network.v1.VmPublicIpv4": {
		"ip_address", "name", "mode", "main", "private_ipv4", "reserved", "state", "guest_status=GUEST", "guest_command",
	},
	"metalhost.network.v1.FirewallRule": {
		"name", "display_name", "state", "direction", "action", "ports", "sources", "destinations", "target_vm=VM", "priority",
	},
	"metalhost.network.v1.SecurityGroup": {
		"name", "display_name", "state", "rules", "member_vms=VMS", "datacenter_name", "create_time_unix",
	},
	"metalhost.network.v1.SecurityGroupRule": {
		"direction", "action", "protocol", "port", "cidr", "security_group", "ip_family", "priority",
	},
	"metalhost.network.v1.LoadBalancer": {
		"name", "display_name", "public_ipv4", "listeners", "backend_interface_ids=BACKENDS", "reconciliation.phase=STATUS", "network_name=NETWORK", "datacenter_name",
	},
	"metalhost.network.v1.LoadBalancerListener": {"port", "backend_port", "protocol", "health_check.port=HEALTH_CHECK_PORT"},
	"metalhost.network.v1.LoadBalancerBackendHealth": {
		"interface_id", "listener_port", "state", "last_check_time",
	},
	"metalhost.wallet.v1.PaymentMethod": {
		"name", "type", "brand", "last4", "exp_month", "exp_year", "is_default=DEFAULT",
	},
	"metalhost.wallet.v1.PublicMeterRate": {"meter", "display_name", "unit_price_minor_decimal=PRICE", "currency", "effective_at_unix"},
	"metalhost.wallet.v1.UsageRow": {
		"bucket_start_unix=FROM", "meter", "resource_label=RESOURCE", "project_name=PROJECT", "datacenter_name", "quantity", "unit", "cost_minor",
	},
	"metalhost.wallet.v1.Invoice": {
		"name", "period_start_unix=FROM", "period_end_unix=TO", "status", "amount_minor", "amount_due_minor",
	},
	"metalhost.wallet.v1.InvoiceLineItem": {
		"display_name", "meter", "quantity", "unit_price_minor_decimal=PRICE", "amount_minor", "tax_minor", "project_name=PROJECT",
	},
	"metalhost.wallet.v1.ProjectSpend": {"display_name", "project_name=PROJECT", "cost_minor"},
	"metalhost.ops.v1.Operation": {
		"name", "kind", "state", "principal", "create_time_unix", "update_time_unix=UPDATED", "error_message=ERROR",
	},
	"metalhost.iam.v1.ApiKey": {
		"key_prefix", "name", "display_name", "scope_project=PROJECT", "create_time_unix", "expires_at_unix", "revoked_at_unix",
	},
	"metalhost.iam.v1.Session": {
		"name", "source", "ip_address", "is_current=CURRENT", "create_time_unix", "last_used_at_unix", "expires_at_unix",
	},
	"metalhost.iam.v1.MFADevice":    {"name", "display_name", "type", "state", "enrolled_at_unix", "last_used_at_unix"},
	"metalhost.iam.v1.Notification": {"id", "summary", "actor", "outcome", "read", "timestamp_unix"},
	"metalhost.monitoring.v1.AlertRule": {
		"id", "spec.display_name=NAME", "spec.enabled=ENABLED", "spec.metric_id=METRIC", "spec.severity=SEVERITY", "sync_status", "sync_error", "last_evaluated_at_unix",
	},
	"metalhost.monitoring.v1.AlertInstance": {
		"rule_id", "vm_name=VM", "load_balancer_name=LOAD_BALANCER", "condition", "health", "incident_id", "transition_time_unix=SINCE",
	},
	"metalhost.monitoring.v1.AlertDestination": {
		"name", "display_name", "kind", "enabled", "verification_status=VERIFICATION", "last_test.state=LAST_TEST",
	},
	"metalhost.monitoring.v1.Incident": {
		"id", "state", "snapshot.rule_name=RULE", "snapshot.severity=SEVERITY", "vm_display_name=VM", "load_balancer_display_name=LOAD_BALANCER", "opened_at_unix", "closed_at_unix", "acknowledged_by",
	},
	"metalhost.monitoring.v1.IncidentTransition": {"create_time_unix=AT", "kind", "principal", "snapshot.value=VALUE"},
	"metalhost.monitoring.v1.MetricQuality":      {"metric_id=METRIC", "status", "observed_at_unix=LAST_SAMPLE"},
	"metalhost.monitoring.v1.MetricDescriptor":   {"id", "display_name", "unit", "source", "description"},
	"metalhost.support.v1.Ticket": {
		"name", "subject", "status", "priority", "category", "created_at", "last_activity_at",
	},
	"metalhost.baremetal.v1.BareMetalSkuOffer": {
		"term_months", "monthly_price_minor", "default_monthly_total_minor", "gpu_hour_price",
	},
	"metalhost.baremetal.v1.BareMetalOrderLine": {
		"server.name", "sku_display_name", "state", "term_months", "line_monthly_minor", "eta_business_days", "status_message",
	},
	"metalhost.baremetal.v1.BareMetalOrderStep":  {"step", "status", "at_unix", "detail"},
	"metalhost.baremetal.v1.BareMetalOrderEvent": {"at_unix", "step", "message"},
	"metalhost.baremetal.v1.BareMetalQuote": {
		"reference", "name", "state", "monthly_total_minor", "prepayment_total_minor", "valid_until_unix", "order_name",
	},
	"metalhost.baremetal.v1.BareMetalQuoteLine": {
		"line_no", "sku_display_name", "quantity", "stock.state", "stock.eta_business_days", "in_stock_quantity", "later_eta_business_days", "unavailable_quantity", "term_months", "server_monthly_minor", "ipv4_monthly_minor", "prepayment_minor",
	},
	"metalhost.baremetal.v1.BareMetalCommitment": {
		"name", "lease_name", "state", "term_months", "month_to_month", "monthly_price_minor", "term_end_date", "end_effective_date",
	},
	"metalhost.baremetal.v1.BareMetalScheduleLine": {
		"due_date", "kind", "amount_minor", "state", "period_start_date", "period_end_date", "invoice_number",
	},
	"metalhost.baremetal.v1.BurnInCheck":   {"name", "passed", "detail"},
	"metalhost.quota.v1.ProjectQuotaUsage": {"quota_key", "current_usage", "effective_limit", "limit_source"},
	// The other commands take an ISO by its object key.
	"metalhost.baremetal.v1.ISOFile": {"object_key", "status", "uploaded_at_unix", "error_message"},
	"metalhost.baremetal.v1.BareMetalHandoverReport": {
		"category", "description", "reported_at_unix", "resolved", "resolution", "resolution_note",
	},
	"metalhost.invoicing.v1.Invoice": {
		"number", "name", "kind", "status", "total_minor", "amount_due_minor", "due_date", "overdue",
	},
	"metalhost.invoicing.v1.InvoiceLine": {
		"description", "service_period_start_date", "service_period_end_date", "amount_minor", "tax_minor",
	},
}

// listTitles names results by the CLI's word for them, where the field that holds them has another.
var listTitles = map[protoreflect.FullName]string{
	"metalhost.baremetal.v1.BareMetalBuildQuote": "saved prices",
	"metalhost.baremetal.v1.BareMetalCommitment": "contracts",
	"metalhost.storage.v1.DiskSnapshot":          "disk backups",
	"metalhost.compute.v1.VmSnapshot":            "VM backups",
	"metalhost.compute.v1.VirtualMachine":        "VMs",
	"metalhost.compute.v1.DeletedVirtualMachine": "deleted VMs",
	"metalhost.iam.v1.MFADevice":                 "MFA devices",
	"metalhost.iam.v1.ApiKey":                    "API keys",
	"metalhost.compute.v1.SSHKey":                "SSH keys",
	"metalhost.baremetal.v1.ISOFile":             "ISOs",
	"metalhost.network.v1.Vpc":                   "VPCs",
	"metalhost.network.v1.PublicIp":              "public IP addresses",
	"metalhost.network.v1.VmPublicIpv4":          "public IPv4 addresses",
	"metalhost.wallet.v1.UsageRow":               "usage",
	"metalhost.wallet.v1.Invoice":                "statements",
}

// column is one table column: a field, or the path to a field of a nested message.
type column struct {
	path  []protoreflect.FieldDescriptor
	title string // the header, when it is not made from the field's name
}

func (c column) field() protoreflect.FieldDescriptor { return c.path[len(c.path)-1] }

// value reads the cell. A list in a cell is cut, so that one row stays one line.
func (c column) value(item protoreflect.Message) string {
	for _, fd := range c.path[:len(c.path)-1] {
		item = item.Get(fd).Message()
	}
	fd := c.field()
	if text := defaultText[fd.FullName()]; text != "" && !item.Has(fd) {
		return text
	}
	switch {
	case fd.FullName() == "metalhost.network.v1.SecurityGroupRule.port":
		return portText(intField(item, "port"), intField(item, "end_port"), "")
	case fd.FullName() == "metalhost.network.v1.SecurityGroupRule.cidr" && !item.Has(fd) && stringField(item, "security_group") == "":
		return "any"
	case fd.IsList() && fd.Name() == "backend_interface_ids", fd.IsList() && fd.Name() == "member_vms":
		return fmt.Sprint(item.Get(fd).List().Len())
	case fd.IsList():
		return listText(fd, item.Get(fd).List(), cellEntries)
	case isTimestamp(fd):
		if !item.Has(fd) {
			return "-"
		}
		seconds := intField(item.Get(fd).Message(), "seconds")
		if c.header() == "AGE" {
			return Age(seconds)
		}
		return When(seconds)
	case isTimeField(fd) && !item.Has(fd):
		return "-"
	case isTimeField(fd) && c.header() == "AGE":
		return Age(item.Get(fd).Int())
	}
	return formatValue(item, fd)
}

const cellEntries = 3

// header names a nested name after what it names: server.name is the SERVER column.
func (c column) header() string {
	if c.title != "" {
		return c.title
	}
	if len(c.path) > 1 && c.field().Name() == "name" {
		return strings.ToUpper(string(c.path[len(c.path)-2].Name()))
	}
	return columnHeader(c.field())
}

// columnAt resolves a listColumns entry. ok is false when the message has no such field, or one that
// does not fit in a cell.
func columnAt(desc protoreflect.MessageDescriptor, entry string) (col column, ok bool) {
	path, title, _ := strings.Cut(entry, "=")
	col.title = title
	parts := strings.Split(path, ".")
	for i, name := range parts {
		fd := desc.Fields().ByName(protoreflect.Name(name))
		if fd == nil {
			return column{}, false
		}
		if last := i == len(parts)-1; last && !fitsCell(fd) || !last && (fd.Message() == nil || fd.IsList() || fd.IsMap()) {
			return column{}, false
		}
		col.path = append(col.path, fd)
		desc = fd.Message()
	}
	return col, true
}

func fitsCell(fd protoreflect.FieldDescriptor) bool {
	return isScalarish(fd) || isTimestamp(fd) || fd.IsList()
}

func isTimestamp(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.MessageKind && !fd.IsList() && !fd.IsMap() && fd.Message().FullName() == "google.protobuf.Timestamp"
}

// selectColumns picks a compact, prioritized set of columns for a list item.
func selectColumns(desc protoreflect.MessageDescriptor) []column {
	if names, ok := listColumns[desc.FullName()]; ok {
		var cols []column
		for _, name := range names {
			if col, ok := columnAt(desc, name); ok {
				cols = append(cols, col)
			}
		}
		if len(cols) > 0 {
			return cols
		}
	}
	priority := []string{
		"name", "organization_name", "display_name", "organization_display_name", "id", "invite_id",
		"host_name", "spec_label", "instance_type", "email", "subject",
		"availability", "state", "power_state", "status", "phase", "role", "severity", "outcome",
		"action", "summary", "author_type", "author_id", "body",
		"datacenter_name", "region", "zone",
		"vcpus", "ram_gib", "total_cores", "size_gib", "storage_gib", "gpu", "gpu_model", "gpu_count",
		"public_ipv4", "endpoint_url", "meter", "quantity", "unit",
		"billing_mode", "monthly_price_minor", "currency", "amount_minor", "cost_minor",
		"actor", "principal", "resource_name",
		"timestamp_unix", "create_time_unix", "created_at_unix", "expires_at_unix", "bucket_start_unix",
	}
	fields := desc.Fields()
	byName := map[string]protoreflect.FieldDescriptor{}
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		byName[string(fd.Name())] = fd
	}
	var cols []column
	for _, name := range priority {
		if fd, ok := byName[name]; ok && isScalarish(fd) {
			cols = append(cols, column{path: []protoreflect.FieldDescriptor{fd}})
		}
		if len(cols) >= 7 {
			break
		}
	}
	if len(cols) == 0 {
		// Fallback: first few scalar fields in declaration order.
		for i := 0; i < fields.Len() && len(cols) < 5; i++ {
			fd := fields.Get(i)
			if isScalarish(fd) {
				cols = append(cols, column{path: []protoreflect.FieldDescriptor{fd}})
			}
		}
	}
	return cols
}

func isScalarish(fd protoreflect.FieldDescriptor) bool {
	if fd.IsList() || fd.IsMap() {
		return false
	}
	return fd.Kind() != protoreflect.MessageKind && fd.Kind() != protoreflect.GroupKind
}

func columnHeader(fd protoreflect.FieldDescriptor) string {
	name := string(fd.Name())
	switch {
	case isTimeField(fd), isTimestamp(fd):
		return timeColumnHeader(name)
	case isExactMoney(fd):
		return strings.ToUpper(strings.TrimSuffix(name, "_minor_decimal"))
	case name == "datacenter_name":
		return "DATACENTER"
	case strings.HasSuffix(name, "_pct"):
		return strings.ToUpper(strings.TrimSuffix(name, "_pct")) + "(%)"
	case strings.HasSuffix(name, "_minor"):
		return strings.ToUpper(strings.TrimSuffix(name, "_minor"))
	case strings.HasSuffix(name, "_gib"):
		return strings.ToUpper(strings.TrimSuffix(name, "_gib")) + "(GiB)"
	}
	return strings.ToUpper(name)
}

// isTimeField reports whether a field holds a unix timestamp the table renders as a relative age.
func isTimeField(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.Int64Kind && strings.HasSuffix(string(fd.Name()), "_unix")
}

// timeColumnHeader derives a distinct header for a unix-time field so messages with several
// timestamps (e.g. ApiKey's create/expires) don't collapse to several identical "AGE" columns.
// The canonical creation time stays "AGE"; everything else uses its semantic prefix.
func timeColumnHeader(name string) string {
	switch name {
	case "create_time_unix", "created_at_unix", "create_time", "created_at":
		return "AGE"
	}
	base := strings.TrimSuffix(name, "_unix")
	base = strings.TrimSuffix(base, "_at")
	base = strings.TrimSuffix(base, "_time")
	if base == "" {
		return "AGE"
	}
	return strings.ToUpper(base)
}

func stateColumnIndex(cols []column) int {
	for i, col := range cols {
		if isStateKey(string(col.field().Name())) {
			return i
		}
	}
	return -1
}

func isStateKey(name string) bool {
	name = strings.ToLower(name)
	if name == "guest" || name == "sync_status" || name == "verification" {
		return true
	}
	name = name[strings.LastIndexByte(name, '.')+1:]
	return name == "state" || name == "status" || name == "phase"
}

// quotaText is a number of a quota: the API writes -1 for one without a limit and for a use that is
// not counted.
func quotaText(field string, v protoreflect.Value) (string, bool) {
	none := map[string]string{"effective_limit": "unlimited", "current_usage": "not counted"}[field]
	n, isNumber := v.Interface().(int64)
	if none == "" || !isNumber {
		return "", false
	}
	if n < 0 {
		return none, true
	}
	return strconv.FormatInt(n, 10), true
}

// formatValue renders a single list-cell value with human formatting.
func formatValue(m protoreflect.Message, fd protoreflect.FieldDescriptor) string {
	name := string(fd.Name())
	if text, ok := quotaText(name, m.Get(fd)); ok {
		return text
	}
	if !m.Has(fd) {
		switch {
		case strings.HasSuffix(name, "_unix"):
			return "-"
		case fd.HasPresence():
			return ""
		case strings.HasSuffix(name, "_minor") && fd.Kind() == protoreflect.Int64Kind:
			return formatMinor(0, siblingCurrency(m))
		case fd.Kind() == protoreflect.BoolKind:
			return "false"
		}
		return ""
	}
	v := m.Get(fd)
	switch {
	case isTimeField(fd):
		return timeText(fd, v.Int())
	case isExactMoney(fd):
		return exactMoney(v.String(), siblingCurrency(m))
	case strings.HasSuffix(name, "_minor"):
		return formatMinor(v.Int(), siblingCurrency(m))
	case namesResource[name]:
		return shortName(v.String())
	}
	return formatScalar(fd, v)
}

// formatDetail formats a scalar for the key:value record view. Like formatValue it humanizes
// timestamps (→ relative age) and money (_minor → currency) so the detail view matches the list
// view, but it keeps resource names full (no shortening) since the record is about one resource.
func formatDetail(m protoreflect.Message, fd protoreflect.FieldDescriptor) string {
	name := string(fd.Name())
	v := m.Get(fd)
	switch {
	case isTimeField(fd):
		return timeText(fd, v.Int())
	case isExactMoney(fd):
		return exactMoney(v.String(), siblingCurrency(m))
	case strings.HasSuffix(name, "_minor"):
		return formatMinor(v.Int(), siblingCurrency(m))
	}
	return formatScalar(fd, v)
}

// namesResource are the fields of a cell that hold the name of a resource of a known kind. Its last
// part is enough there, and the commands take it.
var namesResource = map[string]bool{
	"name": true, "datacenter_name": true, "network_name": true, "vpc_name": true, "project_name": true,
	"scope_project": true, "virtual_machine_name": true, "vm_name": true, "load_balancer_name": true,
	"target_vm": true, "target_lb": true, "attached_vm": true, "source_vm": true, "source_disk": true,
}

// timeText is a time in words. The ends of a period are dates: "12d ago" does not say which month a
// statement is for.
func timeText(fd protoreflect.FieldDescriptor, unix int64) string {
	switch fd.Name() {
	case "period_start_unix", "period_end_unix", "bucket_start_unix":
		if unix > 0 {
			return time.Unix(unix, 0).UTC().Format(time.DateOnly)
		}
	}
	return When(unix)
}

// isExactMoney reports whether a field holds cents with a fraction, as text.
func isExactMoney(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.StringKind && strings.HasSuffix(string(fd.Name()), "_minor_decimal")
}

// exactMoney shows cents with a fraction as an amount, with as many decimals as it takes to tell
// two small rates apart: $0.006507 an hour, $4.75 a month.
func exactMoney(minor, currency string) string {
	cents, ok := new(big.Rat).SetString(strings.TrimSpace(minor))
	if !ok {
		return minor
	}
	amount := new(big.Rat).Quo(cents, big.NewRat(100, 1))
	decimals := 2
	if new(big.Rat).Abs(amount).Cmp(big.NewRat(1, 1)) < 0 {
		decimals = 6
	}
	text := amount.FloatString(decimals)
	if whole, fraction, ok := strings.Cut(text, "."); ok {
		for len(fraction) > 2 && strings.HasSuffix(fraction, "0") {
			fraction = fraction[:len(fraction)-1]
		}
		text = whole + "." + fraction
	}
	symbol := currencySymbol(currency)
	if rest, negative := strings.CutPrefix(text, "-"); negative {
		return "-" + symbol + rest
	}
	return symbol + text
}

// quantityText rounds a quantity that the API gives with many decimals.
func quantityText(quantity string) string {
	n, ok := new(big.Rat).SetString(quantity)
	if !ok {
		return quantity
	}
	text := n.FloatString(4)
	return strings.TrimSuffix(strings.TrimRight(text, "0"), ".")
}

func formatScalar(fd protoreflect.FieldDescriptor, v protoreflect.Value) string {
	switch fd.Kind() {
	case protoreflect.EnumKind:
		if ev := fd.Enum().Values().ByNumber(v.Enum()); ev != nil {
			return trimEnumPrefix(string(fd.Enum().Name()), string(ev.Name()))
		}
		return fmt.Sprintf("%d", v.Enum())
	case protoreflect.BoolKind:
		if v.Bool() {
			return "true"
		}
		return "false"
	case protoreflect.StringKind:
		if fd.Name() == "quantity" {
			return quantityText(v.String())
		}
	}
	return v.String()
}

func siblingCurrency(m protoreflect.Message) string {
	fd := m.Descriptor().Fields().ByName("currency")
	if fd != nil && m.Has(fd) {
		return m.Get(fd).String()
	}
	return ""
}

// ── helpers ────────────────────────────────────────────────────────────────

func writeColumns(w io.Writer, headers []string, rows [][]string, stateCol int, color bool) error {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = displayWidth(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if w := displayWidth(cell); w > widths[i] {
				widths[i] = w
			}
		}
	}
	var b strings.Builder
	writeRow(&b, headers, widths, -1, false)
	for _, row := range rows {
		writeRow(&b, row, widths, stateCol, color)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeRow(b *strings.Builder, cells []string, widths []int, stateCol int, color bool) {
	for i, cell := range cells {
		display := cell
		if color && i == stateCol {
			display = colorize(cell)
		}
		b.WriteString(display)
		if i < len(cells)-1 {
			// Pad based on the raw (uncolored) display width so colors and multibyte
			// runes (e.g. "·") don't break alignment.
			b.WriteString(strings.Repeat(" ", widths[i]-displayWidth(cell)+3))
		}
	}
	b.WriteByte('\n')
}

func stringField(m protoreflect.Message, name string) string {
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil || fd.Kind() != protoreflect.StringKind {
		return ""
	}
	return m.Get(fd).String()
}

func jsonName(fd protoreflect.FieldDescriptor) string {
	return fd.JSONName()
}

// shortName trims a resource path to its final segment for table density
// (projects/p/disks/d → d), leaving full names visible via -o json/yaml.
func shortName(full string) string {
	if i := strings.LastIndexByte(full, '/'); i >= 0 && i < len(full)-1 {
		return full[i+1:]
	}
	return full
}

// formatTimestamp humanizes a google.protobuf.Timestamp to a relative age (e.g. "3h ago").
func formatTimestamp(ts protoreflect.Message) string {
	secFD := ts.Descriptor().Fields().ByName("seconds")
	if secFD == nil {
		return "-"
	}
	return When(ts.Get(secFD).Int())
}

const agoSuffix = " ago"

// When is how long ago a time was ("3h ago"), or how far ahead it is ("in 3h"): a deadline that has
// passed must not read like one that has not.
func When(unix int64) string {
	if unix <= 0 {
		return "-"
	}
	d := time.Since(time.Unix(unix, 0))
	if d <= -time.Minute {
		return "in " + spanText(-d)
	}
	// Less than a minute ahead is the difference between two clocks.
	return spanText(max(d, 0)) + agoSuffix
}

func spanText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func formatMinor(minor int64, currency string) string {
	sym := currencySymbol(currency)
	neg := ""
	if minor < 0 {
		neg, minor = "-", -minor
	}
	return fmt.Sprintf("%s%s%d.%02d", neg, sym, minor/100, minor%100)
}

func currencySymbol(currency string) string {
	if currency == "" || strings.EqualFold(currency, "usd") {
		return "$"
	}
	return strings.ToUpper(currency) + " "
}

// trimEnumPrefix turns STATE_RUNNING → RUNNING using the enum type's implied
// SCREAMING_SNAKE prefix (State → STATE_). UNSPECIFIED-style values are kept.
func trimEnumPrefix(enumType, value string) string {
	prefix := screamingSnake(enumType) + "_"
	if strings.HasPrefix(value, prefix) && len(value) > len(prefix) {
		return value[len(prefix):]
	}
	return value
}

func screamingSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r - 32)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func spaceWords(s string) string {
	return strings.ReplaceAll(s, "_", " ")
}

// renderNames implements -o name / --quiet: print just the full resource name(s),
// one per line, so output pipes cleanly into other commands. Falls back to the
// plain value for non-proto payloads.
func renderNames(w io.Writer, value any) error {
	msg, ok := value.(proto.Message)
	if !ok {
		_, err := fmt.Fprintln(w, value)
		return err
	}
	m := msg.ProtoReflect()
	if listFD, ok := primaryListField(m); ok && !isResource(m) {
		list := m.Get(listFD).List()
		for i := 0; i < list.Len(); i++ {
			if _, err := fmt.Fprintln(w, recordName(list.Get(i).Message())); err != nil {
				return err
			}
		}
		return nil
	}
	if n := recordName(m); n != "" {
		_, err := fmt.Fprintln(w, n)
		return err
	}
	return nil
}

// recordName returns the resource's identifying name, preferring a top-level
// `name` field and falling back to a nested resource's name (e.g. responses that
// wrap a single resource message).
func recordName(m protoreflect.Message) string {
	for _, field := range []string{"name", "id"} {
		if n := stringField(m, field); n != "" {
			return n
		}
	}
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.Kind() == protoreflect.MessageKind && !fd.IsList() && !fd.IsMap() && m.Has(fd) {
			if n := stringField(m.Get(fd).Message(), "name"); n != "" {
				return n
			}
		}
	}
	return stringField(m, "object_key") // an ISO has no other name
}

// ── color ──────────────────────────────────────────────────────────────────

const (
	ansiReset  = "\033[0m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiRed    = "\033[31m"
	ansiDim    = "\033[2m"
)

func colorEnabled(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

func colorize(state string) string {
	c := stateColor(state)
	if c == "" {
		return state
	}
	return c + state + ansiReset
}

// stateColor reads the bad words first: UNHEALTHY holds HEALTHY, and INACTIVE holds ACTIVE.
func stateColor(state string) string {
	switch up := strings.ToUpper(strings.TrimSpace(state)); {
	case up == "":
		return ""
	case containsAny(up, "FAILED", "ERROR", "CANCELLED", "CANCELED", "DELETED", "SUSPENDED", "UNHEALTHY", "DEGRADED", "UNAVAILABLE", "UNPAID", "OVERDUE"):
		return ansiRed
	case containsAny(up, "STOPPED", "DISABLED", "INACTIVE", "CLOSED", "UNSPECIFIED"):
		return ansiDim
	case containsAny(up, "NOT_READY", "UNVERIFIED", "PENDING", "PROVISIONING", "CREATING", "STARTING", "STOPPING", "RESIZING", "UPDATING", "PROCESSING", "DRAINING", "DELETING"):
		return ansiYellow
	case containsAny(up, "RUNNING", "ACTIVE", "READY", "SUCCEEDED", "AVAILABLE", "ATTACHED", "HEALTHY", "OPEN", "PAID", "VERIFIED"):
		return ansiGreen
	}
	return ""
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
