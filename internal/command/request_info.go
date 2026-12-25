package command

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1"
)

// requestInfo is what a request command knows beyond the fields of its request.
type requestInfo struct {
	short, long, example string
	// argument is the field that the first argument of the command fills. It is "name" for every
	// request that has one and creates nothing.
	argument         string
	optionalArgument bool
	required         []string
	// help replaces the general text of a flag.
	help map[string]string
	// prepare fills in what the request needs and the person left out.
	prepare func(*oneRequest) error
	// ask gives the notice and the question before a change that cannot be undone.
	ask func(*oneRequest) (notice, question string)
}

func deletes(what, consequence string) func(*oneRequest) (string, string) {
	return func(r *oneRequest) (string, string) {
		name := r.text("name")
		if name == "" {
			name = r.text("id")
		}
		return consequence, fmt.Sprintf("Delete %s %s?", what, name)
	}
}

var requestInfos = map[string]requestInfo{
	// VPCs and subnets
	"ListVpcs": {short: "List the VPCs of a project"},
	"GetVpc":   {short: "Show a VPC and the datacenters it is in", example: `  metalhost vpc get backend`},
	"CreateVpc": {short: "Create a VPC", required: []string{"display_name"}, example: `
  metalhost vpc create --display-name backend --wait`},
	"UpdateVpc": {short: "Rename a VPC", required: []string{"display_name"}, prepare: fromCurrent("GetVpc", "vpc", "version")},
	"DeleteVpc": {short: "Delete a VPC that has no subnets left", prepare: fromCurrent("GetVpc", "vpc", "version"), ask: deletes("VPC", "")},
	"DetachVpcDatacenter": {short: "Take a VPC out of a datacenter where nothing uses it any more", argument: "vpc_name",
		required: []string{"datacenter_name"}, prepare: generationOfDatacenter,
		help: map[string]string{"withdraw-unused-networks": "also remove the networks of the VPC there that no VM uses"},
		ask: func(r *oneRequest) (string, string) {
			return "", fmt.Sprintf("Take %s out of %s?", r.text("vpc_name"), r.text("datacenter_name"))
		}},
	"ListVpcSubnets": {short: "List the subnets of a VPC", argument: "vpc_name", example: `  metalhost vpc subnet list backend`},
	"GetVpcSubnet":   {short: "Show a subnet"},
	"CreateVpcSubnet": {short: "Create a subnet in a VPC", argument: "vpc_name", required: []string{"display_name", "ipv4_range"}, example: `
  metalhost vpc subnet create backend --display-name web --ipv4-range 10.20.0.0/20 --wait`},
	"UpdateVpcSubnet": {short: "Rename a subnet", required: []string{"display_name"}, prepare: fromCurrent("GetVpcSubnet", "subnet", "version")},
	"DeleteVpcSubnet": {short: "Delete a subnet that no VM uses", prepare: fromCurrent("GetVpcSubnet", "subnet", "version"), ask: deletes("subnet", "")},
	"AttachVpcSubnet": {short: "Make a subnet usable in a datacenter", argument: "subnet_name", required: []string{"datacenter_name"},
		long: "VMs join a network, which is the subnet in one datacenter. `network create` publishes one as well."},

	// Public IPs
	"ListPublicIps":   {short: "List the public IPv4 addresses of a project"},
	"GetPublicIp":     {short: "Show a public IPv4 address", example: `  metalhost public-ip get 203.0.113.7`},
	"ReservePublicIp": {short: "Reserve a public IPv4 address; it is billed until you release it", required: []string{"datacenter_name"}, example: `  metalhost public-ip reserve --display-name web --datacenter us-dal-1`},
	"AttachPublicIp": {short: "Attach a reserved address to a VM", required: []string{"target_vm"}, prepare: attachPublicIP, example: `
  metalhost public-ip attach 203.0.113.7 --vm web-1`},
	"DetachPublicIp": {short: "Take an address off its VM; it stays reserved and billed", prepare: detachPublicIP, ask: func(r *oneRequest) (string, string) {
		return "The address stays reserved and goes on being billed. `metalhost public-ip release` gives it up.", fmt.Sprintf("Take %s off its VM?", r.text("name"))
	}},
	"ReleasePublicIp": {short: "Give an address up for good", prepare: fromCurrent("GetPublicIp", "public_ip", "generation"), ask: func(r *oneRequest) (string, string) {
		return "", fmt.Sprintf("Release %s? Somebody else can get this address, and you cannot ask for it back.", r.addressOf(r.text("name")))
	}},

	// Load balancers
	"ListLoadBalancers": {short: "List the load balancers of a project"},
	"GetLoadBalancer":   {short: "Show a load balancer and the health of its backends"},
	"CreateLoadBalancer": {short: "Create a TCP load balancer with a public address", long: "Listeners are structures, so they come from the file. A backend is a VM's network interface: `metalhost vm network interfaces VM` shows its ID.",
		example: `
  metalhost load-balancer create --display-name web --network default --file - <<'JSON'
  {"listeners": [{"port": 443, "backendPort": 8443, "protocol": "TCP"}],
   "backendInterfaceIds": ["INTERFACE-ID"]}
  JSON`},
	"UpdateLoadBalancer": {short: "Change a load balancer; what you leave out stays as it is",
		prepare: fromCurrent("GetLoadBalancer", "load_balancer", "generation", "display_name", "listeners", "backend_interface_ids", "drain_timeout_seconds")},
	"DeleteLoadBalancer": {short: "Delete a load balancer and give up its public address", prepare: fromCurrent("GetLoadBalancer", "load_balancer", "generation"),
		ask: deletes("load balancer", "Its public address is released with it. You cannot get the same one back.")},

	// Security groups
	"ListSecurityGroups": {short: "List the security groups of a project"},
	"GetSecurityGroup":   {short: "Show a security group and its rules"},
	"CreateSecurityGroup": {short: "Create a security group", required: []string{"display_name", "datacenter_name"}, example: `
  metalhost security-group create --display-name web --file - <<'JSON'
  {"rules": [{"direction": "ingress", "protocol": "tcp", "port": 443, "cidr": "0.0.0.0/0"}]}
  JSON`},
	"UpdateSecurityGroup": {short: "Rename a security group or replace its rules; what you leave out stays as it is",
		long: "`rules` in the file replaces all rules. `\"rules\": []` removes them all.", prepare: updateSecurityGroup},
	"DeleteSecurityGroup":       {short: "Delete a security group", ask: deletes("security group", "")},
	"AddVmToSecurityGroup":      {short: "Put a VM into a security group", argument: "security_group", required: []string{"vm"}, example: `  metalhost security-group add-vm web --vm web-1`},
	"RemoveVmFromSecurityGroup": {short: "Take a VM out of a security group", argument: "security_group", required: []string{"vm"}},

	// A VM's network
	"GetVmNetworkInterfaces": {short: "Show the network interfaces of a VM", argument: "target_vm"},
	"GetVmInternetPolicy":    {short: "Show whether a VM can reach the internet", argument: "target_vm"},
	"UpdateVmInternetPolicy": {short: "Allow or stop a VM's connections to the internet", argument: "target_vm",
		prepare: fromCurrent("GetVmInternetPolicy", "policy", "generation", "allow_outbound_internet", "allow_ipv6_internet"),
		help:    map[string]string{"allow-outbound-internet": "outbound connections to the internet", "allow-ipv6-internet": "IPv6 to and from the internet"},
		example: `  metalhost vm network internet-policy set web-1 --allow-outbound-internet=false`},
	"AddVmIpv4Alias": {short: "Give a VM's interface one more private IPv4 address", argument: "target_vm", prepare: vmInterface},
	"RemoveVmIpv4Alias": {short: "Take an additional private IPv4 address off a VM", argument: "target_vm", required: []string{"lease_id"}, prepare: vmInterface,
		help: map[string]string{"lease-id": "the address, such as 10.144.0.9, or the ID of its lease"}},
	"GetVmPublicAccess": {short: "Show the public IPv4 addresses of a VM", argument: "target_vm"},
	"AddVmPublicIpv4": {short: "Give a VM a public IPv4 address", argument: "target_vm",
		help: map[string]string{"public-ip": "a reserved address to use (default: a new one, billed from then on)"}},
	"RemoveVmPublicIpv4": {short: "Take a public IPv4 address off a VM", argument: "target_vm", required: []string{"public_ip_name"}, prepare: func(r *oneRequest) error {
		if r.input.Get(r.field("keep")).Bool() && r.input.Get(r.field("release")).Bool() {
			return refuse("--keep and --release contradict each other")
		}
		return nil
	}, ask: removePublicIPv4},
	"UpdateVmPublicIpv4": {short: "Change how a VM uses one of its public IPv4 addresses", argument: "target_vm", required: []string{"public_ip_name"}},
	"SetVmDefaultPublicIp": {short: "Choose the public address that a VM's outbound connections come from", argument: "target_vm", required: []string{"public_ip_name"}, prepare: func(r *oneRequest) error {
		if err := vmInterface(r); err != nil {
			return err
		}
		return r.fill("GetPublicIp", map[string]string{"name": "public_ip_name"}, map[string]string{"expected_binding_generation": "public_ip.binding.generation"})
	}},

	// Sizes, quotas, projects
	"QuoteVirtualMachineResize": {short: "Show what a VM would cost at another size", example: `  metalhost vm quote-resize web-1 --vcpus 4 --ram-gib 16`},
	"QuoteDiskResize":           {short: "Show what a disk would cost at another size", argument: "disk_name", required: []string{"new_size_gib"}},
	"ListVMUtilization":         {short: "Show how busy the VMs of a project are"},
	"GetFileShare":              {short: "Show a file share"},
	"RequestQuotaIncrease": {short: "Ask for a higher quota", argument: "quota_key", required: []string{"to_value"}, help: map[string]string{"quota": `which quota, as "metalhost quota list" shows it`},
		example: `  metalhost quota request compute.vm.vcpus --to 64 --reason "load test in January"`},
	"ListMyQuotaRequests": {short: "List your quota requests and what became of them"},
	"ListProjectMembers":  {short: "List who can use a project"},
	"SetProjectMember": {short: "Give somebody a role in a project", argument: "principal", required: []string{"role"}, help: map[string]string{"role": "owner, editor or viewer"},
		example: `  metalhost project members set users/ID --role viewer`},
	"RemoveProjectMember": {short: "Take somebody out of a project", argument: "principal", ask: func(r *oneRequest) (string, string) {
		return "", fmt.Sprintf("Take %s out of %s?", r.text("principal"), r.text("project_name"))
	}},
	"CheckSlugAvailable": {short: "Check whether the short name of an organization or project is free", argument: "slug", required: []string{"kind"}, prepare: func(r *oneRequest) error {
		r.setText("parent", qualifyName(r.cc.profile.Organization, "organizations/"))
		return nil
	}, help: map[string]string{"parent": "organization of the project (defaults to the one in use)"}},

	// Money
	"GetProjectSpendBreakdown": {short: "Show what each project spent", help: map[string]string{"period": "monthly, weekly or daily"}},
	"RedeemPromotionCode":      {short: "Redeem a promotion code", argument: "code"},
	"GetActivePromotion":       {short: "Show the promotion credit that is left"},

	// Webhooks and sign-in
	"CreateSubscription": {short: "Create a webhook and write its secret to a file", required: []string{"name", "endpoint_url"}, prepare: func(r *oneRequest) error {
		r.input.Set(r.field("name"), protoreflect.ValueOfString(webhookName(r.text("name"))))
		return nil
	}, help: map[string]string{"name": "a name for the new webhook, such as acme-builds; no other webhook at Metalhost can have the same one, and that of a deleted webhook stays taken"}, example: `
  metalhost webhook create-from-file --name acme-builds --url https://hooks.example.com/metalhost --event "compute.vm.*" --secret-file webhook-secret`},
	"RotateSubscriptionSecret": {short: "Give a webhook a new signing secret", prepare: fromCurrentAs("GetSubscription", "subscription", map[string]string{"expected_secret_version": "secret_version"}),
		help: map[string]string{"overlap-seconds": "how long the old secret stays valid, up to 86400 (default: it stops at once)"}},
	"RegenerateRecoveryCodes": {short: "Replace your recovery codes; the old ones stop working", argument: "totp_code", help: map[string]string{"totp-code": "the current code of your authenticator app"}},

	// Automation
	"ListCapabilities":    {short: "List the permissions that keys and service accounts can have"},
	"ListServiceAccounts": {short: "List the service accounts of a project"},
	"GetServiceAccount":   {short: "Show a service account"},
	"CreateServiceAccount": {short: "Create a service account", required: []string{"display_name", "permissions"}, example: `
  metalhost automation accounts create --display-name ci --permission compute.read --permission compute.write`},
	"UpdateServiceAccount": {short: "Rename a service account or replace its permissions; what you leave out stays as it is",
		prepare: fromCurrent("GetServiceAccount", "service_account", "version", "display_name", "permissions")},
	"SetServiceAccountState": {short: "Disable a service account, or enable it again", required: []string{"state"}, help: map[string]string{"state": "ACTIVE or DISABLED"},
		prepare: fromCurrent("GetServiceAccount", "service_account", "version")},
	"DeleteServiceAccount": {short: "Delete a service account and its keys", prepare: fromCurrent("GetServiceAccount", "service_account", "version"),
		ask: deletes("service account", "Its keys stop working at once.")},
	"ListCredentials": {short: "List the scoped keys of a project", help: map[string]string{"all-project-credentials": "also the keys of other people; project admins only"}},
	"CreateCredential": {short: "Create a key with chosen permissions", required: []string{"display_name", "permissions"}, help: map[string]string{"service-account": "the service account it belongs to (default: you)", "expires-at": "a date, or 2027-01-31T12:00:00Z (default: in 90 days)"}, example: `
  metalhost automation keys create --display-name ci --permission compute.read --secret-file ./ci.key`},
	"RotateCredential": {short: "Replace a key by a new one", help: map[string]string{"overlap-seconds": "how long the old key stays valid, up to 86400 (default: it stops at once)"}},
	"RevokeCredential": {short: "Stop a key for good", ask: func(r *oneRequest) (string, string) {
		return "", fmt.Sprintf("Revoke key %s? What uses it stops working at once.", r.text("name"))
	}},
	"ListGitHubTrusts": {short: "List the GitHub workflows that may sign in to a project"},
	"CreateGitHubTrust": {short: "Let a GitHub workflow sign in without a stored key",
		long: "The web app sets this up step by step. Here the whole policy comes from the file."},
	"UpdateGitHubTrust": {short: "Rename a GitHub trust policy or replace its permissions; what you leave out stays as it is",
		prepare: fromList("ListGitHubTrusts", "name", "name", map[string]string{"expected_version": "version", "display_name": "display_name", "permissions": "permissions"})},
	"SetGitHubTrustState": {short: "Disable a GitHub trust policy, or enable it again", required: []string{"state"}, help: map[string]string{"state": "ACTIVE or DISABLED"},
		prepare: fromList("ListGitHubTrusts", "name", "name", map[string]string{"expected_version": "version"})},
	"DeleteGitHubTrust": {short: "Delete a GitHub trust policy", prepare: fromList("ListGitHubTrusts", "name", "name", map[string]string{"expected_version": "version"}),
		ask: deletes("GitHub trust policy", "The workflows that sign in with it stop working at once.")},
	"BeginGitHubSetup":  {short: "Start the setup of a GitHub trust policy (used by the web app)"},
	"GetGitHubSetup":    {short: "Show how far the setup of a GitHub trust policy is", argument: "id"},
	"SubmitGitHubSetup": {short: "Send the identity of a GitHub workflow to its setup (run by the workflow)"},

	// Monitoring
	"ListMetricDescriptors": {short: "List the metrics that VMs and load balancers have"},
	"ListVMMonitoring":      {short: "List the VMs of a project and whether metrics arrive"},
	"QueryVMMonitoring": {short: "Show the measurements of a VM", required: []string{"metric_ids"}, prepare: lastHour,
		help:    map[string]string{"metric": `metric ID (up to 8, repeatable); "metalhost monitoring catalog" lists them`, "from": "start: a date, or 2027-01-31T12:00:00Z (default: an hour before the end)", "to": "end (default: now)"},
		example: `  metalhost monitoring query web-1 --metric cpu_utilization_pct --metric memory_used_bytes`},
	"GetEnhancedMonitoring": {short: "Show whether monitoring inside a VM is set up"},
	"EnableEnhancedMonitoring": {short: "Allow monitoring inside a VM", long: "This never stops or starts the VM. When the status says that a restart is required, stop the VM first, run this with --confirm-device-attachment, and start it again.",
		help: map[string]string{"confirm-device-attachment": "yes, add the monitoring device to the stopped VM"}},
	"SetEnhancedMonitoringPaused": {short: "Pause monitoring inside a VM, or go on", required: []string{"paused"}, prepare: installation,
		help: map[string]string{"paused": "true pauses it, false goes on"}, example: `  metalhost monitoring guest set-paused web-1 --paused=false`},
	"RevokeEnhancedMonitoring": {short: "End monitoring inside a VM", prepare: installation, ask: func(r *oneRequest) (string, string) {
		return "The collector stays installed in the VM, but its measurements are refused from now on.", fmt.Sprintf("End monitoring inside %s?", r.text("name"))
	}},
	"InstallGuestCollector": {short: "Install the monitoring collector inside a VM", prepare: installation,
		help: map[string]string{"confirm-installation": "yes, install the collector with administrator rights in the VM"}},
	"ListAlertRules": {short: "List the alert rules of a project"},
	"SaveAlertRule": {short: "Create an alert rule, or replace one", long: "Without an ID this creates a new rule. To replace one, take it from `monitoring rules list -o json`, change it, and give its version as expectedVersion.",
		argument: "id", optionalArgument: true, prepare: newRuleID},
	"DeleteAlertRule": {short: "Delete an alert rule", argument: "id", prepare: fromList("ListAlertRules", "id", "id", map[string]string{"expected_version": "version"}),
		ask: deletes("alert rule", "")},
	"PreviewAlertRule":   {short: "Show what an alert rule would have done"},
	"ListAlertInstances": {short: "Show what an alert rule sees at the moment", argument: "rule_id"},
	"ListIncidents":      {short: "List the incidents of a project", help: map[string]string{"state": "OPEN, RECOVERED or RETIRED"}},
	"GetIncidentSummary": {short: "Count the open incidents of a project"},
	"GetIncident":        {short: "Show an incident and what happened in it", argument: "id"},
	"UpdateIncident": {short: "Acknowledge or snooze an incident", argument: "id", required: []string{"action"}, prepare: fromCurrentBy("GetIncident", "id", "incident", "version"),
		help: map[string]string{"action": "ACKNOWLEDGE, SNOOZE or UNSNOOZE", "duration-seconds": "for SNOOZE: 900, 3600, 14400 or 86400"}},
	"ListAlertDestinations":          {short: "List where alerts of a project are sent"},
	"ListAlertDestinationCandidates": {short: "List the people and webhooks that alerts could be sent to", required: []string{"kind"}, help: map[string]string{"kind": "EMAIL or WEBHOOK"}},
	"SaveAlertDestination": {short: "Add a place where alerts are sent, or change one", long: "kind is EMAIL, WEBHOOK, SLACK, DISCORD or TEAMS. The last three need webhookUrl, which is stored encrypted and never shown again. Without a name in the destination, a new one is made. To change one, give its name, and its version as expectedVersion.",
		prepare: newDestinationName},
	"DeleteAlertDestination": {short: "Stop sending alerts to a destination", prepare: fromList("ListAlertDestinations", "name", "name", map[string]string{"expected_version": "version"}),
		ask: deletes("alert destination", "")},
	"RequestDestinationVerification": {short: "Send a new code to an email destination"},
	"VerifyAlertDestination": {short: "Confirm an email destination with the code that was sent", required: []string{"code"},
		prepare: fromList("ListAlertDestinations", "name", "name", map[string]string{"verification_id": "pending_verification_id"})},
	"TestAlertDestination": {short: "Send a test alert", argument: "destination_name"},
	"GetDestinationTest":   {short: "Show whether a test alert arrived", argument: "id"},
}

func (r *oneRequest) field(name string) protoreflect.FieldDescriptor {
	return r.input.Descriptor().Fields().ByName(protoreflect.Name(name))
}

// missing reports whether the person left out one of the fields.
func (r *oneRequest) missing(fields map[string]string) bool {
	for field := range fields {
		if !r.given[field] {
			return true
		}
	}
	return false
}

// service is the full name of the service whose request this is.
func (r *oneRequest) service() string { return r.cmd.Annotations["rpc-service"] }

// fill reads something with another request of the same service, and fills in the fields that the
// person left out. by maps the fields of that request to those of this one, and from the fields of
// this one to a path in the answer.
func (r *oneRequest) fill(method string, by, from map[string]string) error {
	if !r.missing(from) {
		return nil
	}
	md, err := findMethod(r.service(), method)
	if err != nil {
		return err
	}
	req := dynamicpb.NewMessage(md.Input())
	for field, own := range by {
		req.Set(md.Input().Fields().ByName(protoreflect.Name(field)), protoreflect.ValueOfString(r.text(own)))
	}
	if fd := md.Input().Fields().ByName("project_name"); fd != nil {
		req.Set(fd, protoreflect.ValueOfString(r.cc.profile.Project))
	}
	answer, err := r.cc.dynamicCall(r.cmd.Context(), md, req)
	if err != nil {
		return err
	}
	r.take(answer.ProtoReflect(), from)
	return nil
}

func (r *oneRequest) take(m protoreflect.Message, from map[string]string) {
	for field, path := range from {
		if r.given[field] {
			continue
		}
		if v, ok := at(m, path); ok {
			r.set(field, sameValue(r.input, r.field(field), v))
		}
	}
}

// at follows a path of field names.
func at(m protoreflect.Message, path string) (protoreflect.Value, bool) {
	name, rest, more := strings.Cut(path, ".")
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil || !m.Has(fd) && fd.HasPresence() {
		return protoreflect.Value{}, false
	}
	if more {
		return at(m.Get(fd).Message(), rest)
	}
	return m.Get(fd), true
}

// sameValue is v as a value of fd. A list belongs to the field it was read from.
func sameValue(m protoreflect.Message, fd protoreflect.FieldDescriptor, v protoreflect.Value) protoreflect.Value {
	if !fd.IsList() {
		return v
	}
	list := m.NewField(fd)
	for i := 0; i < v.List().Len(); i++ {
		list.List().Append(v.List().Get(i))
	}
	return list
}

// fromCurrent fills in the version of the resource that the request names, and the settings that
// stay as they are. versionField is "version" or "generation".
func fromCurrent(method, resource, versionField string, settings ...string) func(*oneRequest) error {
	from := map[string]string{"expected_" + versionField: versionField}
	for _, setting := range settings {
		from[setting] = setting
	}
	return fromCurrentAs(method, resource, from)
}

func fromCurrentAs(method, resource string, from map[string]string) func(*oneRequest) error {
	return currentBy(method, "", resource, from)
}

func fromCurrentBy(method, key, resource, versionField string) func(*oneRequest) error {
	return currentBy(method, key, resource, map[string]string{"expected_" + versionField: versionField})
}

func currentBy(method, key, resource string, from map[string]string) func(*oneRequest) error {
	paths := map[string]string{}
	for field, path := range from {
		paths[field] = resource + "." + path
	}
	return func(r *oneRequest) error {
		by := key
		if by == "" {
			by = "name"
			if r.field("name") == nil {
				by = "target_vm"
			}
		}
		return r.fill(method, map[string]string{by: by}, paths)
	}
}

// fromList does the same for a resource that can only be listed.
func fromList(method, key, own string, from map[string]string) func(*oneRequest) error {
	return func(r *oneRequest) error {
		if !r.missing(from) {
			return nil
		}
		project, err := requireProject(r.cc, "")
		if err != nil {
			return err
		}
		found := false
		err = eachListed(r.cmd, r.cc, nameKind{service: r.service(), list: method, scope: "project_name"}, listScope{"project_name": project}, func(item protoreflect.Message) {
			if stringSubField(item, key) == r.text(own) {
				found = true
				r.take(item, from)
			}
		})
		if err == nil && !found {
			return connect.NewError(connect.CodeNotFound, fmt.Errorf("%s was not found in %s", r.text(own), project))
		}
		return err
	}
}

// idOf is a UUID that follows from the ID of the request, so that the same request sent again names
// the same new resource.
func (r *oneRequest) idOf(what string) string {
	sum := sha256.Sum256([]byte(what + r.text(r.id)))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func newRuleID(r *oneRequest) error {
	id := strings.ToLower(r.text("id")) // the API takes no capitals, which some programs make
	if id == "" {
		id = r.idOf("rule")
	}
	r.input.Set(r.field("id"), protoreflect.ValueOfString(id))
	return nil
}

func newDestinationName(r *oneRequest) error {
	fd := r.field("destination")
	if !r.input.Has(fd) {
		return refuse("say where the alerts go, in the request: metalhost monitoring destinations save --file FILE")
	}
	destination := r.input.Mutable(fd).Message()
	for field, value := range map[string]string{"name": "alert-destinations/" + r.idOf("destination"), "project_name": r.cc.profile.Project} {
		if own := destination.Descriptor().Fields().ByName(protoreflect.Name(field)); !destination.Has(own) {
			destination.Set(own, protoreflect.ValueOfString(value))
		}
	}
	return nil
}

func generationOfDatacenter(r *oneRequest) error {
	if r.given["expected_generation"] {
		return nil
	}
	client, err := r.cc.networkClient()
	if err != nil {
		return err
	}
	resp, err := client.GetVpc(r.cmd.Context(), connect.NewRequest(&networkv1.GetVpcRequest{Name: r.text("vpc_name")}))
	if err != nil {
		return err
	}
	for _, dc := range resp.Msg.GetVpc().GetDatacenters() {
		if dc.GetDatacenterName() == r.text("datacenter_name") {
			r.set("expected_generation", protoreflect.ValueOfInt64(dc.GetGeneration()))
			return nil
		}
	}
	return refuse("%s is not in %s", r.text("vpc_name"), r.text("datacenter_name"))
}

func updateSecurityGroup(r *oneRequest) error {
	// This program knows every field of a rule, so it can replace all of them.
	r.set("policy_schema_version", protoreflect.ValueOfInt32(2))
	return r.fill("GetSecurityGroup", map[string]string{"name": "name"}, map[string]string{
		"etag": "security_group.etag", "display_name": "security_group.display_name", "rules": "security_group.rules",
	})
}

// interfacesOf reads the network interfaces of a VM.
func (r *oneRequest) interfacesOf(vm string) ([]*networkv1.VmNetworkInterface, error) {
	client, err := r.cc.networkClient()
	if err != nil {
		return nil, err
	}
	resp, err := client.GetVmNetworkInterfaces(r.cmd.Context(), connect.NewRequest(&networkv1.GetVmNetworkInterfacesRequest{ProjectName: r.cc.profile.Project, TargetVm: vm}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.GetInterfaces(), nil
}

// oneInterface is the interface with the ID, or the only one of the VM.
func (r *oneRequest) oneInterface(vm, id string) (*networkv1.VmNetworkInterface, error) {
	all, err := r.interfacesOf(vm)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, nic := range all {
		if nic.GetId() == id || id == "" && len(all) == 1 {
			return nic, nil
		}
		v4, _ := interfaceAddresses(nic)
		ids = append(ids, nic.GetId()+"  "+v4)
	}
	if len(all) == 0 {
		return nil, refuse("%s has no network interface", vm)
	}
	return nil, refuse("say which interface of %s with --interface-id:\n  %s", vm, strings.Join(ids, "\n  "))
}

func vmInterface(r *oneRequest) error {
	id, lease := r.text("interface_id"), ""
	if r.field("lease_id") != nil {
		lease = r.text("lease_id")
	}
	address, notAddress := netip.ParseAddr(lease)
	if id != "" && r.given["expected_generation"] && notAddress != nil {
		return nil
	}
	if notAddress == nil && id == "" {
		// The address says which interface is meant.
		all, err := r.interfacesOf(r.text("target_vm"))
		if err != nil {
			return err
		}
		for _, nic := range all {
			if leaseOf(nic, address) != "" {
				id = nic.GetId()
			}
		}
	}
	nic, err := r.oneInterface(r.text("target_vm"), id)
	if err != nil {
		return err
	}
	r.setText("interface_id", nic.GetId())
	r.set("expected_generation", protoreflect.ValueOfInt64(nic.GetGeneration()))
	if notAddress == nil {
		found := leaseOf(nic, address)
		if found == "" {
			return refuse("%s does not have the address %s", r.text("target_vm"), address)
		}
		r.input.Set(r.field("lease_id"), protoreflect.ValueOfString(found))
	}
	return nil
}

func leaseOf(nic *networkv1.VmNetworkInterface, address netip.Addr) string {
	for _, a := range nic.GetAddresses() {
		text, _, _ := strings.Cut(a.GetAddressRange(), "/")
		if held, err := netip.ParseAddr(text); err == nil && held == address {
			return a.GetLeaseId()
		}
	}
	return ""
}

func attachPublicIP(r *oneRequest) error {
	if !r.given["private_ipv4"] {
		all, err := r.interfacesOf(r.text("target_vm"))
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return refuse("%s has no network interface", r.text("target_vm"))
		}
		r.setText("private_ipv4", all[0].GetDefaultSourceIpv4())
		if all[0].GetDefaultSourceIpv4() == "" {
			for _, a := range all[0].GetAddresses() {
				text, _, _ := strings.Cut(a.GetAddressRange(), "/")
				if held, err := netip.ParseAddr(text); err == nil && held.Is4() {
					r.setText("private_ipv4", text)
					break
				}
			}
		}
	}
	return fromCurrent("GetPublicIp", "public_ip", "generation")(r)
}

func detachPublicIP(r *oneRequest) error {
	client, err := r.cc.networkClient()
	if err != nil {
		return err
	}
	read := func(name string) (*networkv1.PublicIp, error) {
		resp, err := client.GetPublicIp(r.cmd.Context(), connect.NewRequest(&networkv1.GetPublicIpRequest{Name: name}))
		if err != nil {
			return nil, err
		}
		if resp.Msg.GetPublicIp().GetBinding() == nil {
			return nil, refuse("%s is not attached to a VM", name)
		}
		return resp.Msg.GetPublicIp(), nil
	}
	if r.given["binding_id"] && r.given["expected_generation"] {
		return nil // everything is said in the request, as an exact retry has to
	}
	ip, err := read(r.text("name"))
	if err != nil {
		return err
	}
	r.setText("binding_id", ip.GetBinding().GetId())
	r.set("expected_generation", protoreflect.ValueOfInt64(ip.GetBinding().GetGeneration()))
	next := r.text("replacement_default_public_ip_name")
	if next == "" {
		return nil
	}
	replacement, err := read(next)
	if err != nil {
		return err
	}
	r.set("expected_replacement_binding_generation", protoreflect.ValueOfInt64(replacement.GetBinding().GetGeneration()))
	if r.given["expected_interface_generation"] {
		return nil
	}
	all, err := r.interfacesOf(ip.GetBinding().GetTargetVm())
	if err != nil {
		return err
	}
	private, _ := netip.ParseAddr(ip.GetBinding().GetPrivateIpv4())
	for _, nic := range all {
		if leaseOf(nic, private) != "" {
			r.set("expected_interface_generation", protoreflect.ValueOfInt64(nic.GetGeneration()))
		}
	}
	return nil
}

func removePublicIPv4(r *oneRequest) (string, string) {
	question := fmt.Sprintf("Take %s off %s?", r.addressOf(r.text("public_ip_name")), r.text("target_vm"))
	switch {
	case r.input.Get(r.field("keep")).Bool():
		return "The address stays reserved and goes on being billed.", question
	case r.input.Get(r.field("release")).Bool():
		return "The address is given up. You cannot get it back.", question
	}
	return "An address that you did not reserve is given up, and you cannot get it back. --keep reserves it for you, and it goes on being billed.", question
}

// addressOf names a public IP by its address too: a question about a bare ID says nothing.
func (r *oneRequest) addressOf(name string) string {
	client, err := r.cc.networkClient()
	if err != nil {
		return name
	}
	resp, err := client.GetPublicIp(r.cmd.Context(), connect.NewRequest(&networkv1.GetPublicIpRequest{Name: name}))
	if err != nil || resp.Msg.GetPublicIp().GetIpAddress() == "" {
		return name
	}
	return resp.Msg.GetPublicIp().GetIpAddress() + " (" + name + ")"
}

func lastHour(r *oneRequest) error {
	r.set("end_time_unix", protoreflect.ValueOfInt64(time.Now().Unix()))
	r.set("start_time_unix", protoreflect.ValueOfInt64(r.input.Get(r.field("end_time_unix")).Int()-3600))
	return nil
}

func installation(r *oneRequest) error {
	err := r.fill("GetEnhancedMonitoring", map[string]string{"name": "name"}, map[string]string{"installation_id": "monitoring.installation_id"})
	if err == nil && r.text("installation_id") == "" {
		return refuse("monitoring inside %s is not set up; `metalhost monitoring guest enable` does that", r.text("name"))
	}
	return err
}
