package command

import (
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	_ "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/monitoring/v1"
)

func newAutomationCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "automation", Short: "Scoped keys, service accounts, and GitHub trust policies"}
	cmd.AddCommand(observabilityRPC(opts, "capabilities", "metalhost.iam.v1.AutomationService", "ListCapabilities", false, false))
	for _, group := range []struct {
		name, short string
		methods     [][2]string
	}{
		{"accounts", "Service accounts: users for programs, which own keys", [][2]string{{"list", "ListServiceAccounts"}, {"get", "GetServiceAccount"}, {"create", "CreateServiceAccount"}, {"update", "UpdateServiceAccount"}, {"state", "SetServiceAccountState"}, {"delete", "DeleteServiceAccount"}}},
		{"keys", "Keys with few permissions, for you or a service account", [][2]string{{"list", "ListCredentials"}, {"create", "CreateCredential"}, {"rotate", "RotateCredential"}, {"revoke", "RevokeCredential"}}},
		{"github", "GitHub Actions that may sign in without a stored key", [][2]string{{"list", "ListGitHubTrusts"}, {"create", "CreateGitHubTrust"}, {"update", "UpdateGitHubTrust"}, {"state", "SetGitHubTrustState"}, {"delete", "DeleteGitHubTrust"}}},
	} {
		sub := &cobra.Command{Use: group.name, Short: group.short}
		for _, method := range group.methods {
			secret := group.name == "keys" && (method[0] == "create" || method[0] == "rotate")
			sub.AddCommand(observabilityRPC(opts, method[0], "metalhost.iam.v1.AutomationService", method[1], method[0] != "list" && method[0] != "get", secret))
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

func newMonitoringCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "monitoring", Short: "Measurements of VMs and load balancers, alert rules, incidents and alert destinations"}
	cmd.AddCommand(newMonitoringConfigCommand(opts), newPromQLCommand(opts))
	for _, method := range [][2]string{{"catalog", "ListMetricDescriptors"}, {"vms", "ListVMMonitoring"}, {"query", "QueryVMMonitoring"}} {
		cmd.AddCommand(observabilityRPC(opts, method[0], "metalhost.monitoring.v1.MonitoringService", method[1], false, false))
	}
	guest := &cobra.Command{Use: "guest", Short: "Measurements from inside a VM, such as file systems and processes", Long: "Measurements from inside a VM. A small collector in the VM sends them.\n\nLook at `metalhost monitoring guest status NAME` first. A VM that was made without the monitoring device needs a restart: stop it, run `metalhost monitoring guest enable NAME --confirm-device-attachment`, and start it again. No command here stops or starts a VM by itself."}
	for _, method := range [][2]string{{"status", "GetEnhancedMonitoring"}, {"enable", "EnableEnhancedMonitoring"}, {"set-paused", "SetEnhancedMonitoringPaused"}, {"revoke", "RevokeEnhancedMonitoring"}} {
		guest.AddCommand(observabilityRPC(opts, method[0], "metalhost.monitoring.v1.MonitoringService", method[1], method[0] != "status", false))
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
			sub.AddCommand(observabilityRPC(opts, method[0], "metalhost.monitoring.v1.AlertService", method[1], write, false))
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
