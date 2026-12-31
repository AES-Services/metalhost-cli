package command

import (
	"cmp"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Tables show the last part of a resource name, a hostname and a display name. The API takes only
// whole names. The lookup in this file makes every command take what the tables show, so that a
// name can be copied from a list into the next command.

// nameKind says how a name that a person typed becomes the whole name of one kind of resource.
type nameKind struct {
	title string // "disk", for messages
	see   string // the command that lists them, for messages

	// prefix completes an ID by itself, for names without a project in them.
	prefix string
	// idOnly: nothing but the ID identifies one, so the prefix always applies and nothing is looked up.
	idOnly bool

	// service and list name the RPC that lists the kind; scope is the request field that limits it.
	service, list, scope string
}

var nameKinds = map[string]nameKind{
	"vm":              {title: "VM", see: "vm list", prefix: "virtual-machines/", service: "metalhost.compute.v1.ComputeService", list: "ListVirtualMachines", scope: "project_name"},
	"vm-snapshot":     {title: "VM backup", see: "vm snapshot list", service: "metalhost.compute.v1.ComputeService", list: "ListVmSnapshots", scope: "project_name"},
	"ssh-key":         {title: "SSH key", see: "vm ssh-key list", service: "metalhost.compute.v1.SSHKeysService", list: "ListSSHKeys", scope: "project_name"},
	"disk":            {title: "disk", see: "disk list", service: "metalhost.storage.v1.StorageService", list: "ListDisks", scope: "project_name"},
	"iso":             {title: "ISO", see: "baremetal iso list", service: "metalhost.baremetal.v1.BareMetalService", list: "ListBareMetalISOs", scope: "project_name"},
	"disk-backup":     {title: "disk backup", see: "disk backup list", service: "metalhost.storage.v1.StorageService", list: "ListSnapshots", scope: "project_name"},
	"backup-schedule": {title: "backup schedule", see: "storage backup-schedule list", service: "metalhost.storage.v1.StorageService", list: "ListSnapshotSchedules", scope: "project_name"},
	"file-share":      {title: "file share", see: "file-share list", service: "metalhost.storage.v1.StorageService", list: "ListFileShares", scope: "project_name"},
	"network":         {title: "network", see: "network list", service: networkService, list: "ListNetworks", scope: "project_name"},
	"vpc":             {title: "VPC", see: "vpc list", service: networkService, list: "ListVpcs", scope: "project_name"},
	"subnet":          {title: "subnet", see: "vpc subnet list --vpc VPC", service: networkService, list: "ListVpcSubnets", scope: "vpc_name"},
	"public-ip":       {title: "public IP", see: "public-ip list", service: networkService, list: "ListPublicIps", scope: "project_name"},
	"load-balancer":   {title: "load balancer", see: "load-balancer list", service: networkService, list: "ListLoadBalancers", scope: "project_name"},
	"security-group":  {title: "security group", see: "security-group list", service: networkService, list: "ListSecurityGroups", scope: "project_name"},
	"firewall-rule":   {title: "firewall rule", see: "firewall list", service: networkService, list: "ListFirewallRules", scope: "project_name"},
	"webhook":         {title: "webhook", see: "webhook list", service: "metalhost.webhooks.v1.WebhooksService", list: "ListSubscriptions", scope: "project_name"},
	"service-account": {title: "service account", see: "automation accounts list", service: "metalhost.iam.v1.AutomationService", list: "ListServiceAccounts", scope: "project_name"},
	"credential":      {title: "key", see: "automation keys list", service: "metalhost.iam.v1.AutomationService", list: "ListCredentials", scope: "project_name"},
	"github-trust":    {title: "GitHub trust policy", see: "automation github list", service: "metalhost.iam.v1.AutomationService", list: "ListGitHubTrusts", scope: "project_name"},
	"alert-rule":      {title: "alert rule", see: "monitoring rules list", service: "metalhost.monitoring.v1.AlertService", list: "ListAlertRules", scope: "project_name"},
	"destination":     {title: "alert destination", see: "monitoring destinations list", service: "metalhost.monitoring.v1.AlertService", list: "ListAlertDestinations", scope: "project_name"},
	"api-key":         {title: "API key", see: "iam keys list", prefix: "api-keys/", service: "metalhost.iam.v1.IamService", list: "ListApiKeys"},
	"mfa-device":      {title: "MFA device", see: "iam mfa list", service: "metalhost.iam.v1.IamService", list: "ListMFADevices"},
	"datacenter":      {title: "datacenter", prefix: "datacenters/", idOnly: true},
	"organization":    {title: "organization", prefix: "organizations/", idOnly: true},
	"operation":       {title: "operation", prefix: "operations/", idOnly: true},
	"session":         {title: "session", prefix: "sessions/", idOnly: true},
	"ticket":          {title: "ticket", prefix: "tickets/", idOnly: true},
	"server":          {title: "server", prefix: serverPrefix, idOnly: true},
	"billing-account": {title: "billing account", prefix: "billing-accounts/", idOnly: true},
	"wallet":          {title: "wallet", prefix: "wallets/", idOnly: true},
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// projectName completes the name of a project. The API knows a project as
// organizations/ORG/projects/PROJECT, while tables show PROJECT. The organization is the active
// one, or else that of the active project. Without either, the API looks for projects/PROJECT in the
// organizations of the caller.
func (c *commandContext) projectName(typed string) string {
	typed = strings.TrimSpace(typed)
	slug := strings.TrimPrefix(typed, "projects/")
	if slug == "" || strings.Contains(slug, "/") {
		return typed
	}
	org := qualifyName(c.profile.Organization, "organizations/")
	if org == "" {
		org, _, _ = strings.Cut(c.profile.Project, "/projects/")
	}
	if !strings.HasPrefix(org, "organizations/") {
		return "projects/" + slug
	}
	return org + "/projects/" + slug
}

// resolveName returns the whole name of the resource that typed identifies. A whole name is
// returned as it is. An ID, a display name, a hostname or a public address is looked up in the
// active project or organization, and has to belong to exactly one resource there.
func resolveName(cmd *cobra.Command, cc *commandContext, kindName, typed string) (string, error) {
	kind, ok := nameKinds[kindName]
	if !ok {
		return "", fmt.Errorf("no name lookup for %q", kindName)
	}
	typed = strings.TrimSpace(typed)
	if typed == "" || strings.Contains(typed, "/") {
		return typed, nil
	}
	if kind.idOnly || kind.prefix != "" && uuidPattern.MatchString(typed) {
		return kind.prefix + typed, nil
	}
	found, where, err := lookUpName(cmd, cc, kind, typed)
	if err != nil {
		return "", err
	}
	switch len(found) {
	case 0:
		return "", &exitError{code: exitNotFound, message: fmt.Sprintf("no %s %q%s. `metalhost %s` shows what there is.", kind.title, typed, where, kind.see)}
	case 1:
		name := found[0]
		if lastPart(name) != typed {
			// The person typed a name that can change. Say which resource it is, before anything is asked or done.
			fmt.Fprintf(cmd.ErrOrStderr(), "%s is %s\n", typed, name)
		}
		return name, nil
	default:
		return "", refuse("%d %ss are called %q%s. Use the whole name of the one you mean:\n  %s", len(found), kind.title, typed, where, strings.Join(found, "\n  "))
	}
}

// lookUpName lists the kind and returns the whole names that typed fits. An ID wins over a
// display name, so nobody can hide a resource by naming another one after its ID.
func lookUpName(cmd *cobra.Command, cc *commandContext, kind nameKind, typed string) (found []string, where string, err error) {
	scopes, where, err := scopesOf(cmd, cc, kind)
	if err != nil {
		return nil, "", err
	}
	var byID, byLabel []string
	for _, scope := range scopes {
		err := eachListed(cmd, cc, kind, scope, func(item protoreflect.Message) {
			name := ownName(item)
			switch {
			case name == "":
			case lastPart(name) == typed:
				byID = append(byID, name)
			case hasLabel(item, typed) && !revoked(item):
				byLabel = append(byLabel, name)
			}
		})
		if err != nil {
			return nil, "", err
		}
	}
	if len(byID) > 0 {
		return byID, where, nil
	}
	sort.Strings(byLabel)
	return byLabel, where, nil
}

// listScope is what one list is limited to: request fields and their values.
type listScope map[string]string

// resolveBackupTarget is the VM or the disk that typed names.
func resolveBackupTarget(cmd *cobra.Command, cc *commandContext, typed string) (string, error) {
	vms, _, err := lookUpName(cmd, cc, nameKinds["vm"], typed)
	if err != nil {
		return "", err
	}
	disks, where, err := lookUpName(cmd, cc, nameKinds["disk"], typed)
	if err != nil {
		return "", err
	}
	switch found := append(vms, disks...); len(found) {
	case 0:
		return "", &exitError{code: exitNotFound, message: fmt.Sprintf("no VM and no disk %q%s", typed, where)}
	case 1:
		fmt.Fprintf(cmd.ErrOrStderr(), "%s is %s\n", typed, found[0])
		return found[0], nil
	default:
		return "", refuse("more than one VM or disk is called %q%s. Use the whole name of the one you mean:\n  %s", typed, where, strings.Join(found, "\n  "))
	}
}

// scopesOf returns the lists that have all resources of a kind, and says in words where they are.
func scopesOf(cmd *cobra.Command, cc *commandContext, kind nameKind) (scopes []listScope, where string, err error) {
	if kind.scope == "" {
		return []listScope{{}}, "", nil
	}
	if kind.scope == "vpc_name" {
		// A subnet is listed by its VPC, and the person has not said which.
		vpcs, where, err := listNames(cmd, cc, nameKinds["vpc"])
		for _, vpc := range vpcs {
			scopes = append(scopes, listScope{kind.scope: vpc})
		}
		return scopes, where, err
	}
	project, err := requireProject(cc, "")
	if err != nil {
		return nil, "", err
	}
	scopes = []listScope{{kind.scope: project}}
	if kind.list == "ListCredentials" {
		// That list has one's own keys. The keys of a service account have a list each.
		accounts, _, err := listNames(cmd, cc, nameKinds["service-account"])
		if err != nil && connect.CodeOf(err) != connect.CodePermissionDenied {
			return nil, "", err
		}
		for _, account := range accounts {
			scopes = append(scopes, listScope{kind.scope: project, "service_account": account})
		}
	}
	return scopes, " in " + project, nil
}

func listNames(cmd *cobra.Command, cc *commandContext, kind nameKind) (names []string, where string, err error) {
	project, err := requireProject(cc, "")
	if err != nil {
		return nil, "", err
	}
	err = eachListed(cmd, cc, kind, listScope{kind.scope: project}, func(item protoreflect.Message) {
		if name := ownName(item); name != "" {
			names = append(names, name)
		}
	})
	return names, " in " + project, err
}

// eachListed calls fn for every resource of the kind, on all pages.
func eachListed(cmd *cobra.Command, cc *commandContext, kind nameKind, scope listScope, fn func(protoreflect.Message)) error {
	md, err := findMethod(kind.service, kind.list)
	if err != nil {
		return err
	}
	fields := map[string]string{}
	for field, value := range scope {
		fields[field] = value
	}
	for {
		req := newRequest(md, fields)
		page, err := cc.dynamicCall(cmd.Context(), md, req)
		if err != nil {
			return err
		}
		m := page.ProtoReflect()
		if fd := primaryRepeatedField(m); fd != nil {
			for i, list := 0, m.Get(fd).List(); i < list.Len(); i++ {
				fn(list.Get(i).Message())
			}
		}
		next := nextPageToken(page)
		if next == "" || next == fields["page_token"] {
			return nil
		}
		fields["page_token"] = next
	}
}

// ownName is what identifies a resource: its name, or its ID where it has no name, as an alert rule.
// An ISO has neither, but an object key that ends in its file name.
func ownName(item protoreflect.Message) string {
	return cmp.Or(stringSubField(item, "name"), stringSubField(item, "id"), stringSubField(item, "object_key"))
}

// displayName is the name that a person gave a resource. An alert rule has it among its settings.
func displayName(item protoreflect.Message) string {
	if fd := item.Descriptor().Fields().ByName("spec"); fd != nil && fd.Message() != nil && !fd.IsList() && item.Has(fd) {
		return stringSubField(item.Get(fd).Message(), "display_name")
	}
	return stringSubField(item, "display_name")
}

// hasLabel reports whether one of the texts by which people know a resource is exactly typed.
func hasLabel(item protoreflect.Message, typed string) bool {
	if displayName(item) == typed {
		return true
	}
	for _, field := range []string{"hostname", "public_ipv4", "ipv4_address", "ip_address"} {
		if stringSubField(item, field) == typed {
			return true
		}
	}
	return false
}

// revoked reports whether a key does not work any more: it was revoked, or its time is over, as that
// of a key that was replaced. The key that replaced it can have its name.
func revoked(item protoreflect.Message) bool {
	fields := item.Descriptor().Fields()
	fd := fields.ByName("revoked_at_unix")
	if fd == nil {
		return false
	}
	if item.Has(fd) {
		return true
	}
	expires := fields.ByName("expires_at_unix")
	return expires != nil && item.Has(expires) && item.Get(expires).Int() <= time.Now().Unix()
}

func lastPart(name string) string { return name[strings.LastIndex(name, "/")+1:] }

// namedArguments maps a command to the kind of its first argument.
var namedArguments = map[string]string{
	"vm get": "vm", "vm delete": "vm", "vm start": "vm", "vm stop": "vm", "vm restart": "vm",
	"vm resize": "vm", "vm reimage": "vm", "vm console": "vm", "vm metrics": "vm",
	"vm autorenew": "vm", "vm renew": "vm", "vm eject-iso": "vm",
	"vm snapshot get": "vm-snapshot", "vm snapshot delete": "vm-snapshot",
	"vm ssh-key delete": "ssh-key",
	"network delete":    "network", "firewall delete": "firewall-rule",
	"file-share delete": "file-share", "storage file-share delete": "file-share",
	"storage backup-schedule update": "backup-schedule", "storage backup-schedule delete": "backup-schedule",
	"project get": "project", "project update": "project", "project delete": "project",
	"catalog datacenter health": "datacenter",
	"ops get":                   "operation", "ops wait": "operation",
	"iam keys revoke": "api-key", "iam sessions revoke": "session", "iam mfa revoke": "mfa-device", "iam mfa verify": "mfa-device",
	"support ticket get": "ticket", "support ticket reply": "ticket", "support ticket close": "ticket",
	"webhook get": "webhook", "webhook update": "webhook", "webhook delete": "webhook", "webhook deliveries": "webhook",
	"wallet account get": "billing-account", "wallet get": "wallet", "wallet balance": "wallet", "wallet top-up list": "wallet",
	"wallet auto-recharge get": "wallet", "wallet auto-recharge configure": "wallet",
	"wallet alerts get": "wallet", "wallet alerts configure": "wallet",
}

// namedFlags maps a flag to the kind it names, on every command that has it and is not in
// flagsOfCommands.
var namedFlags = map[string]string{
	"vm": "vm", "vpc": "vpc", "subnet": "subnet", "network": "network", "security-group": "security-group",
	"public-ip": "public-ip", "replacement-public-ip": "public-ip", "load-balancer": "load-balancer",
	"service-account": "service-account", "destination": "destination", "disk": "disk", "from-backup": "disk-backup", "snapshot": "vm-snapshot",
	"billing-account": "billing-account", "wallet": "wallet",
	"region": "datacenter", "datacenter": "datacenter", "org": "organization", "project": "project",
}

// flagsOfCommands names the kind of flags whose meaning depends on the command.
var flagsOfCommands = map[string]map[string]string{
	"storage backup-schedule create":               {"target": "backup-target"},
	"storage backup-schedule list":                 {"target": "backup-target"},
	"firewall create":                              {"destination": "", "forward-public-ip": "public-ip"}, // a range of addresses
	"vm create":                                    {"ssh-key-name": "ssh-key", "boot-disk-name": "disk", "install-iso": "iso"},
	"baremetal iso attach":                         {"object-key": "iso"},
	"baremetal iso delete":                         {"object-key": "iso"},
	"vm from-backup":                               {"ssh-key-name": "ssh-key"},
	"vm clone":                                     {"source": "vm"},
	"vm quote-resize":                              {"name": "vm"},
	"file-share get":                               {"name": "file-share"},
	"load-balancer get":                            {"name": "load-balancer"},
	"load-balancer update":                         {"name": "load-balancer"},
	"load-balancer delete":                         {"name": "load-balancer"},
	"public-ip get":                                {"name": "public-ip"},
	"public-ip attach":                             {"name": "public-ip"},
	"public-ip detach":                             {"name": "public-ip"},
	"public-ip release":                            {"name": "public-ip"},
	"security-group get":                           {"name": "security-group"},
	"security-group update":                        {"name": "security-group"},
	"security-group delete":                        {"name": "security-group"},
	"vpc get":                                      {"name": "vpc"},
	"vpc update":                                   {"name": "vpc"},
	"vpc delete":                                   {"name": "vpc"},
	"vpc subnet get":                               {"name": "subnet"},
	"vpc subnet update":                            {"name": "subnet"},
	"vpc subnet delete":                            {"name": "subnet"},
	"webhook rotate":                               {"name": "webhook"},
	"webhook rotate-secret":                        {"name": "webhook"},
	"automation accounts get":                      {"name": "service-account"},
	"automation accounts update":                   {"name": "service-account"},
	"automation accounts state":                    {"name": "service-account"},
	"automation accounts delete":                   {"name": "service-account"},
	"automation keys rotate":                       {"name": "credential"},
	"automation keys revoke":                       {"name": "credential"},
	"automation github update":                     {"name": "github-trust"},
	"automation github state":                      {"name": "github-trust"},
	"automation github delete":                     {"name": "github-trust"},
	"monitoring rules delete":                      {"id": "alert-rule"},
	"monitoring rules instances":                   {"rule-id": "alert-rule"},
	"monitoring destinations delete":               {"name": "destination"},
	"monitoring destinations verify":               {"name": "destination"},
	"monitoring guest status":                      {"name": "vm"},
	"monitoring guest enable":                      {"name": "vm"},
	"monitoring guest set-paused":                  {"name": "vm"},
	"monitoring guest revoke":                      {"name": "vm"},
	"monitoring guest install-collector":           {"name": "vm"},
	"monitoring query":                             {"name": "vm"},
	"monitoring destinations request-verification": {"name": "destination"},
}

// flagKind is the kind that a flag of a command names, or "" when it names no resource.
func flagKind(path, flag string) string {
	if kind, ok := flagsOfCommands[path][flag]; ok {
		return kind
	}
	return namedFlags[flag]
}

// kindOfVerb maps the kinds of get, describe and delete to the kinds here.
func kindOfVerb(kind string) string {
	if kind == "baremetal" {
		return "server"
	}
	return kind
}

// commandKey is the path of a command without the program's name, as the maps above write it.
// The disk commands exist twice, as `disk` and as `storage disk`.
func commandKey(cmd *cobra.Command) string {
	_, path, _ := strings.Cut(cmd.CommandPath(), " ")
	return path
}

// argumentKindOf is the kind of the first argument of a command. For a request command it is the
// kind of the flag that the argument stands for.
func argumentKindOf(cmd *cobra.Command) string {
	path := commandKey(cmd)
	if field := cmd.Annotations["rpc-argument"]; field != "" {
		flag := strings.ReplaceAll(field, "_", "-")
		if name, ok := requestFlagNames[field]; ok {
			flag = name
		}
		if kind := flagsOfCommands[path][flag]; kind != "" {
			return kind
		}
		return namedFlags[flag]
	}
	return argumentKind(path)
}

func argumentKind(path string) string {
	if kind, ok := namedArguments[path]; ok {
		return kind
	}
	switch path = strings.TrimPrefix(path, "storage "); path {
	case "disk get", "disk delete", "disk resize", "disk attach", "disk detach", "disk update", "disk backup create":
		return "disk"
	case "disk backup get", "disk backup delete":
		return "disk-backup"
	}
	return ""
}

// stringFlag is a flag that a person set on this command, with one text or several.
type stringFlag struct {
	name  string
	value pflag.Value
}

// replace puts fn's answer in the place of each text of the flag.
func (f stringFlag) replace(fn func(string) (string, error)) error {
	if list, ok := f.value.(pflag.SliceValue); ok {
		texts := list.GetSlice()
		for i, text := range texts {
			whole, err := fn(text)
			if err != nil {
				return fmt.Errorf("--%s: %w", f.name, err)
			}
			texts[i] = whole
		}
		return list.Replace(texts)
	}
	whole, err := fn(f.value.String())
	if err != nil {
		return fmt.Errorf("--%s: %w", f.name, err)
	}
	return f.value.Set(whole)
}

func setStringFlags(cmd *cobra.Command) (flags []stringFlag) {
	cmd.Flags().Visit(func(f *pflag.Flag) {
		switch f.Value.Type() {
		case "string", "stringSlice", "stringArray":
			flags = append(flags, stringFlag{name: f.Name, value: f.Value})
		}
	})
	return flags
}

// checkPairs refuses a label or annotation that is not KEY=VALUE, which would be dropped otherwise.
func checkPairs(f stringFlag) error {
	list, ok := f.value.(pflag.SliceValue)
	if !ok {
		return nil
	}
	for _, pair := range list.GetSlice() {
		if key, _, ok := strings.Cut(pair, "="); !ok || strings.TrimSpace(key) == "" {
			return refuse("--%s: %q is not KEY=VALUE. A comma begins the next one; a value with a comma in it needs quotes of its own: --%s '\"note=a, b\"'", f.name, pair, f.name)
		}
	}
	return nil
}

// installNameLookup prepares every command in the tree. A command takes names as the tables show
// them: the lookup runs before the command itself, so the command, its question and its messages see
// whole names only. And no command ignores a word that it does not know.
func installNameLookup(root *cobra.Command, opts *rootOptions) {
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
		if cmd == root {
			return // cobra itself refuses an unknown word there
		}
		if !cmd.Runnable() && cmd.HasSubCommands() {
			refuseUnknownSubcommand(cmd)
			return
		}
		cmd.Args = argumentsOf(cmd)
		if kind := argumentKindOf(cmd); kind != "" && cmd.ValidArgsFunction == nil {
			cmd.ValidArgsFunction = completeNames(opts, kind)
		}
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			if kind := flagKind(commandKey(cmd), f.Name); nameKinds[kind].list != "" {
				_ = cmd.RegisterFlagCompletionFunc(f.Name, completeFlag(opts, kind)) // fails only for a flag that has one
			}
		})
		run := cmd.RunE
		if run == nil {
			return
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			opts.ctx, opts.stderr = cmd.Context(), cmd.ErrOrStderr()
			// A command with a --datacenter of its own takes --region for it.
			if own := cmd.LocalFlags().Lookup("datacenter"); own != nil && !own.Changed && own.Value.Type() == "string" && regionGiven(cmd) {
				if err := cmd.Flags().Set("datacenter", opts.region); err != nil {
					return err
				}
			}
			args, err := resolveTyped(cmd, opts, args)
			if err != nil {
				return err
			}
			return run(cmd, args)
		}
	}
	walk(root)
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return refuse("%v\n`%s --help` lists the flags.", err, cmd.CommandPath())
	})
}

// refuseUnknownSubcommand makes a group fail on a word that is none of its commands. Without it,
// `vm stopp web-1` prints help and succeeds, and a script goes on as if the VM had stopped.
func refuseUnknownSubcommand(group *cobra.Command) {
	group.DisableFlagsInUseLine = true
	group.Args = cobra.ArbitraryArgs
	group.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return unknownSubcommand(cmd, args[0])
	}
}

func unknownSubcommand(cmd *cobra.Command, word string) error {
	message := fmt.Sprintf("`%s` has no command %q", cmd.CommandPath(), word)
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	if close := cmd.SuggestionsFor(word); len(close) > 0 {
		message += ". Did you mean " + strings.Join(close, " or ") + "?"
	}
	return refuse("%s\n`%s --help` lists them.", message, cmd.CommandPath())
}

// argumentsOf checks the words after a command, and refuses extra ones where the command takes none.
func argumentsOf(cmd *cobra.Command) cobra.PositionalArgs {
	check := cmd.Args
	if check == nil {
		check = cobra.NoArgs
		if strings.ContainsAny(cmd.Use, " ") {
			check = cobra.ArbitraryArgs
		}
	}
	return func(cmd *cobra.Command, args []string) error {
		if check(cmd, args) == nil {
			return nil
		}
		if len(args) > 0 && cmd.HasSubCommands() {
			return unknownSubcommand(cmd, args[0])
		}
		usage := strings.TrimSuffix(cmd.UseLine(), " [flags]")
		if len(args) > 0 && !strings.Contains(cmd.Use, " ") {
			return refuse("`%s` takes no name or other word: %q", cmd.CommandPath(), args[0])
		}
		return refuse("usage: %s", usage)
	}
}

// typedContext is the context in which the names on a command line are looked up.
func typedContext(cmd *cobra.Command, opts *rootOptions) (*commandContext, error) {
	cc, err := loadCommandContext(opts)
	if err != nil {
		return nil, err
	}
	// Some commands have a --project of their own, which the program's --project does not see.
	if f := cmd.Flags().Lookup("project"); f != nil && f.Changed {
		cc.profile.Project = cc.projectName(f.Value.String())
	}
	return cc, nil
}

func resolveTyped(cmd *cobra.Command, opts *rootOptions, args []string) ([]string, error) {
	path := commandKey(cmd)
	if strings.HasPrefix(path, "profile ") {
		// A profile keeps its scope as it was typed. It is completed when the profile is used, with
		// the profile's own organization and not with that of the active one.
		return args, nil
	}
	var cc *commandContext
	resolve := func(kind, typed string) (string, error) {
		if typed = strings.TrimSpace(typed); typed == "" || strings.Contains(typed, "/") && kind != "project" {
			return typed, nil
		}
		if cc == nil {
			apiEndpoint(cmd, opts)
			var err error
			if cc, err = typedContext(cmd, opts); err != nil {
				return "", err
			}
		}
		if kind == "project" {
			return cc.projectName(typed), nil
		}
		if kind == "backup-target" {
			return resolveBackupTarget(cmd, cc, typed)
		}
		return resolveName(cmd, cc, kind, typed)
	}
	for _, flag := range setStringFlags(cmd) {
		if flag.name == "label" || flag.name == "annotation" {
			if err := checkPairs(flag); err != nil {
				return nil, err
			}
			continue
		}
		kind := flagKind(path, flag.name)
		if kind == "" {
			continue
		}
		if err := flag.replace(func(typed string) (string, error) { return resolve(kind, typed) }); err != nil {
			return nil, err
		}
	}
	if generic := map[string]bool{"get": true, "describe": true, "delete": true}; generic[path] && len(args) == 2 {
		if h, ok := lookupResource(args[0]); ok {
			name, err := resolve(kindOfVerb(h.kind), args[1])
			if err != nil {
				return nil, err
			}
			return []string{args[0], name}, nil
		}
	}
	if kind := argumentKindOf(cmd); kind != "" && len(args) > 0 {
		name, err := resolve(kind, args[0])
		if err != nil {
			return nil, err
		}
		args = append([]string{name}, args[1:]...)
	}
	return args, nil
}
