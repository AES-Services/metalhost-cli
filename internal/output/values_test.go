package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	monitoringv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/monitoring/v1"
	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/ops/v1"
	quotav1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/quota/v1"
	walletv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1"
)

func written(t *testing.T, format string, msg proto.Message) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Write(&buf, format, msg); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// words is a table without its spacing.
func words(table string) string {
	var lines []string
	for line := range strings.Lines(table) {
		lines = append(lines, strings.Join(strings.Fields(line), " "))
	}
	return strings.Join(lines, "\n")
}

func TestTables(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  proto.Message
		want []string
		not  []string
	}{
		{"an empty wallet has a balance", &walletv1.GetWalletBalanceResponse{WalletName: "wallets/acme-usd", Currency: "USD"},
			[]string{"balance: $0.00", "walletName: wallets/acme-usd"}, nil},
		{"money below a cent", &walletv1.ListPublicMeterRatesResponse{PublicMeterRates: []*walletv1.PublicMeterRate{{Meter: "compute.vcpu", Currency: "USD", UnitPriceMinorDecimal: "0.1712"}}},
			[]string{"$0.001712"}, nil},
		{"quotas", &quotav1.GetMyQuotasResponse{ProjectName: "projects/p", Quotas: []*quotav1.ProjectQuotaUsage{
			{QuotaKey: "vcpus", EffectiveLimit: 64}, {QuotaKey: "ips", EffectiveLimit: -1, CurrentUsage: -1}}},
			[]string{"vcpus 0 64", "ips not counted unlimited"}, []string{"-1"}},
		{"a rule says what is allowed", &networkv1.GetSecurityGroupResponse{SecurityGroup: &networkv1.SecurityGroup{Name: "projects/p/securityGroups/1", Rules: []*networkv1.SecurityGroupRule{
			{Protocol: "tcp", Port: 8000, EndPort: 8010, Peer: &networkv1.SecurityGroupRule_Cidr{Cidr: "10.0.0.0/8"}}, {Protocol: "icmp"}}}},
			[]string{"RULES:", "ingress allow tcp 8000-8010 10.0.0.0/8", "ingress allow icmp all"}, []string{"PRIORITY"}},
		{"an incident without transitions", &monitoringv1.GetIncidentResponse{Incident: &monitoringv1.Incident{Id: "i-1", VmDisplayName: "web"}},
			[]string{"id: i-1", "web"}, []string{"found"}},
		{"a change with nothing to tell", &walletv1.DetachPaymentMethodResponse{}, []string{"Done."}, []string{"empty"}},
		{"an operation", &opsv1.Operation{Name: "operations/1", Metadata: map[string]string{"display_name_snapshot": "web", "vm_namespace": "inner"}},
			[]string{"metadata.display_name_snapshot: web"}, []string{"inner"}},
		{"nothing listed", &networkv1.ListVpcsResponse{}, []string{"No VPCs found."}, []string{"Done"}},
		{"the resource before its operation", &networkv1.CreateVpcResponse{Vpc: &networkv1.Vpc{Name: "projects/p/vpcs/1", DisplayName: "web"}, OperationName: "operations/1"},
			[]string{"name: projects/p/vpcs/1", "displayName: web", "operation: operations/1"}, []string{"vpc.name"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := words(written(t, "table", tc.msg))
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("no %q in\n%s", want, got)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("%q is in\n%s", not, got)
				}
			}
		})
	}
}

// A script that asks for the balance must not get null for an empty wallet.
func TestJSONHasZeroAmounts(t *testing.T) {
	msg := &walletv1.GetWalletBalanceResponse{WalletName: "wallets/a&b", Currency: "USD"}
	for _, format := range []string{"json", "yaml"} {
		got := written(t, format, msg)
		if !strings.Contains(got, "balanceMinor") {
			t.Errorf("%s has no amount:\n%s", format, got)
		}
		if !strings.Contains(got, "wallets/a&b") {
			t.Errorf("%s changes the text:\n%s", format, got)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(written(t, "json", msg)), &parsed); err != nil || parsed["balanceMinor"] != "0" {
		t.Errorf("%v, %v", parsed, err)
	}
}

func TestStateColors(t *testing.T) {
	for state, color := range map[string]string{
		"RUNNING": ansiGreen, "ACTIVE": ansiGreen, "INACTIVE": ansiDim, "UNHEALTHY": ansiRed, "FAILED": ansiRed, "PROVISIONING": ansiYellow,
	} {
		if got := stateColor(state); got != color {
			t.Errorf("%s: %q, want %q", state, got, color)
		}
	}
}
