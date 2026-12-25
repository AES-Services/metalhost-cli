package command

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1/networkv1connect"
)

type firewallAPI struct {
	networkv1connect.UnimplementedNetworkServiceHandler
	listed  *networkv1.ListFirewallRulesRequest
	created *networkv1.CreateFirewallRuleRequest
	deleted string
}

func (a *firewallAPI) ListFirewallRules(_ context.Context, r *connect.Request[networkv1.ListFirewallRulesRequest]) (*connect.Response[networkv1.ListFirewallRulesResponse], error) {
	a.listed = r.Msg
	return connect.NewResponse(&networkv1.ListFirewallRulesResponse{}), nil
}

func (a *firewallAPI) CreateFirewallRule(_ context.Context, r *connect.Request[networkv1.CreateFirewallRuleRequest]) (*connect.Response[networkv1.CreateFirewallRuleResponse], error) {
	a.created = r.Msg
	return connect.NewResponse(&networkv1.CreateFirewallRuleResponse{}), nil
}

func (a *firewallAPI) DeleteFirewallRule(_ context.Context, r *connect.Request[networkv1.DeleteFirewallRuleRequest]) (*connect.Response[networkv1.DeleteFirewallRuleResponse], error) {
	a.deleted = r.Msg.GetName()
	return connect.NewResponse(&networkv1.DeleteFirewallRuleResponse{}), nil
}

func runFirewall(t *testing.T, api *firewallAPI, terminal bool, answer string, args ...string) cliResult {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_ORGANIZATION", "METALHOST_REGION", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	t.Setenv("METALHOST_PROJECT", "projects/p")
	saved := stdinIsTerminal
	stdinIsTerminal = func(*cobra.Command) bool { return terminal }
	defer func() { stdinIsTerminal = saved }()
	mux := http.NewServeMux()
	mux.Handle(networkv1connect.NewNetworkServiceHandler(api))
	server := httptest.NewServer(mux)
	defer server.Close()
	return runCLI(t, answer, append([]string{"--endpoint", server.URL, "firewall"}, args...)...)
}

func TestFirewallListScope(t *testing.T) {
	for _, tc := range []struct {
		name, project, vm string
		args              []string
	}{
		{"the active project", "projects/p", "", nil},
		{"another project", "projects/other", "", []string{"--project", "projects/other"}},
		{"a VM, which can be in another project", "", "virtual-machines/v", []string{"--vm", "virtual-machines/v"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &firewallAPI{}
			got := runFirewall(t, api, false, "", append([]string{"list"}, tc.args...)...)
			if got.code != 0 || api.listed.GetProjectName() != tc.project || api.listed.GetTargetVm() != tc.vm {
				t.Fatalf("code %d, asked for %v:\n%s", got.code, api.listed, got.stderr)
			}
		})
	}
}

func TestFirewallRuleOpenToTheInternetSaysSo(t *testing.T) {
	const note = "This rule lets in anyone on the internet (22, 443/tcp)."
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"no source", nil, true},
		{"a source", []string{"--source", "203.0.113.0/24"}, false},
		{"every address, by name", []string{"--source", "0.0.0.0/0"}, false},
		{"a rule that denies", []string{"--action", "deny"}, false},
		{"outbound", []string{"--direction", "egress"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &firewallAPI{}
			got := runFirewall(t, api, true, "", append([]string{"create", "--vm", "virtual-machines/v", "--port", "22", "--port", "443/tcp"}, tc.args...)...)
			if got.code != 0 || api.created == nil {
				t.Fatalf("code %d, sent %v:\n%s", got.code, api.created, got.stderr)
			}
			if strings.Contains(got.stderr, note) != tc.want {
				t.Errorf("stderr:\n%s", got.stderr)
			}
		})
	}
}

func TestFirewallDeleteAsksAtTheTerminal(t *testing.T) {
	const rule = "projects/p/firewall-rules/r"
	api := &firewallAPI{}
	if got := runFirewall(t, api, true, "n\n", "delete", rule); got.code == 0 || api.deleted != "" {
		t.Fatalf("no: code %d, deleted %q:\n%s", got.code, api.deleted, got.stderr)
	}
	if got := runFirewall(t, api, true, "", "delete", rule, "--yes"); got.code != 0 || api.deleted != rule {
		t.Fatalf("--yes: code %d, deleted %q:\n%s", got.code, api.deleted, got.stderr)
	}
	api.deleted = ""
	if got := runFirewall(t, api, false, "", "delete", rule); got.code != 0 || api.deleted != rule {
		t.Fatalf("a script: code %d, deleted %q:\n%s", got.code, api.deleted, got.stderr)
	}
}

func TestPingRuleHasNoPort(t *testing.T) {
	for _, value := range []string{"icmp", "ICMP", "0/icmp"} {
		got, err := parsePortMappings([]string{value})
		if err != nil || len(got) != 1 || got[0].GetProtocol() != "icmp" || got[0].GetPort() != 0 || got[0].GetEndPort() != 0 {
			t.Errorf("%s: %v, %v", value, got, err)
		}
	}
	for _, value := range []string{"1/icmp", "1-2/icmp", "8:8/icmp"} {
		if got, err := parsePortMappings([]string{value}); err == nil || !strings.Contains(err.Error(), "--port icmp") {
			t.Errorf("%s: %v, %v", value, got, err)
		}
	}
}
