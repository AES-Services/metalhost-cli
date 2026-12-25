package command

import (
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	_ "github.com/AES-Services/metalhost-sdk/gen/go/aes/monitoring/v1"
)

func newAutomationCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "automation", Short: "Scoped keys, service accounts, and GitHub trust policies"}
	cmd.AddCommand(observabilityRPC(opts, "capabilities", "aes.iam.v1.AutomationService", "ListCapabilities", false, false))
	for _, group := range []struct {
		name    string
		methods [][2]string
	}{
		{"accounts", [][2]string{{"list", "ListServiceAccounts"}, {"get", "GetServiceAccount"}, {"create", "CreateServiceAccount"}, {"update", "UpdateServiceAccount"}, {"state", "SetServiceAccountState"}, {"delete", "DeleteServiceAccount"}}},
		{"keys", [][2]string{{"list", "ListCredentials"}, {"create", "CreateCredential"}, {"rotate", "RotateCredential"}, {"revoke", "RevokeCredential"}}},
		{"github", [][2]string{{"list", "ListGitHubTrusts"}, {"create", "CreateGitHubTrust"}, {"update", "UpdateGitHubTrust"}, {"state", "SetGitHubTrustState"}, {"delete", "DeleteGitHubTrust"}}},
	} {
		sub := &cobra.Command{Use: group.name, Short: "Manage " + group.name + " using the public API contract"}
		for _, method := range group.methods {
			secret := group.name == "keys" && (method[0] == "create" || method[0] == "rotate")
			sub.AddCommand(observabilityRPC(opts, method[0], "aes.iam.v1.AutomationService", method[1], method[0] != "list" && method[0] != "get", secret))
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

func newMonitoringCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "monitoring", Short: "Project metric capabilities, samples, rules, incidents, and destinations"}
	cmd.AddCommand(newMonitoringConfigCommand(opts), newPromQLCommand(opts))
	for _, method := range [][2]string{{"catalog", "ListMetricDescriptors"}, {"vms", "ListVMMonitoring"}, {"query", "QueryVMMonitoring"}} {
		cmd.AddCommand(observabilityRPC(opts, method[0], "aes.monitoring.v1.MonitoringService", method[1], false, false))
	}
	guest := &cobra.Command{Use: "guest", Short: "Optional guest monitoring enrollment (never automatically stops or starts a VM)", Long: "Inspect status first. Existing VMs without the identity device require an explicitly approved stop/start: stop using the compute command, wait for completion, enable with confirm_device_attachment=true, then explicitly start the VM. Prepared new VMs need no restart. Enrollment returns public installation configuration, not an API key. Revocation blocks ingestion but does not uninstall guest software."}
	for _, method := range [][2]string{{"status", "GetEnhancedMonitoring"}, {"enable", "EnableEnhancedMonitoring"}, {"set-paused", "SetEnhancedMonitoringPaused"}, {"revoke", "RevokeEnhancedMonitoring"}} {
		guest.AddCommand(observabilityRPC(opts, method[0], "aes.monitoring.v1.MonitoringService", method[1], method[0] != "status", false))
	}
	cmd.AddCommand(guest)
	for _, group := range []struct {
		name    string
		methods [][2]string
	}{
		{"rules", [][2]string{{"list", "ListAlertRules"}, {"save", "SaveAlertRule"}, {"delete", "DeleteAlertRule"}, {"preview", "PreviewAlertRule"}, {"instances", "ListAlertInstances"}}},
		{"incidents", [][2]string{{"list", "ListIncidents"}, {"summary", "GetIncidentSummary"}, {"get", "GetIncident"}, {"update", "UpdateIncident"}}},
		{"destinations", [][2]string{{"list", "ListAlertDestinations"}, {"candidates", "ListAlertDestinationCandidates"}, {"save", "SaveAlertDestination"}, {"delete", "DeleteAlertDestination"}, {"request-verification", "RequestDestinationVerification"}, {"verify", "VerifyAlertDestination"}, {"test", "TestAlertDestination"}, {"test-status", "GetDestinationTest"}}},
	} {
		sub := &cobra.Command{Use: group.name, Short: "Manage monitoring " + group.name}
		for _, method := range group.methods {
			write := !strings.HasPrefix(method[1], "List") && !strings.HasPrefix(method[1], "Get") && method[0] != "preview"
			sub.AddCommand(observabilityRPC(opts, method[0], "aes.monitoring.v1.AlertService", method[1], write, false))
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

// responseUnmarshal decodes server responses. Fields newer than this build's
// descriptors are ignored, so additive API changes do not break the CLI.
// Requests the user supplies stay strict.
var responseUnmarshal = protojson.UnmarshalOptions{DiscardUnknown: true}

func decodeResponse(body []byte, out proto.Message) error {
	return responseUnmarshal.Unmarshal(body, out)
}
