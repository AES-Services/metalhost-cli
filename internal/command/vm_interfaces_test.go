package command

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1/networkv1connect"
)

type interfacesAPI struct {
	networkv1connect.UnimplementedNetworkServiceHandler
	interfaces []*networkv1.VmNetworkInterface
}

func (a *interfacesAPI) GetVmNetworkInterfaces(context.Context, *connect.Request[networkv1.GetVmNetworkInterfacesRequest]) (*connect.Response[networkv1.GetVmNetworkInterfacesResponse], error) {
	return connect.NewResponse(&networkv1.GetVmNetworkInterfacesResponse{Interfaces: a.interfaces}), nil
}

func listInterfaces(t *testing.T, api *interfacesAPI, args ...string) cliResult {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(networkv1connect.NewNetworkServiceHandler(api))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	reachAt(t, server)
	return runCLI(t, "", append([]string{"--endpoint", testEndpoint, "--project", testProject, "vm", "network", "interfaces", "--vm", "virtual-machines/id-1"}, args...)...)
}

func TestInterfacesShowTheirAddresses(t *testing.T) {
	api := &interfacesAPI{interfaces: []*networkv1.VmNetworkInterface{
		{Id: "nic-1", MacAddress: "02:00:00:00:00:01", Generation: 3, ObservedGeneration: 3, DesiredState: "PRESENT", Addresses: []*networkv1.VmNetworkAddress{
			{AddressRange: "192.0.2.20/32", Role: "ALIAS_IPV4"},
			{AddressRange: "2001:db8:1::/64", Role: "IPV6_PREFIX"},
			{AddressRange: "192.0.2.10/32", Role: "PRIMARY_IPV4"},
		}},
		{Id: "nic-2", Slot: 1, MacAddress: "02:00:00:00:00:02", Generation: 2, ObservedGeneration: 1, DesiredState: "PRESENT",
			// The VPC being ready does not make this interface ready.
			Reconciliation: &networkv1.VpcNetworkReconciliationStatus{Phase: "READY", MatchesCurrentIntent: true}},
		{Id: "nic-3", Slot: 2, Generation: 2, ObservedGeneration: 2, DesiredState: "ABSENT"},
	}}
	got := listInterfaces(t, api)
	if got.code != 0 {
		t.Fatalf("code %d:\n%s", got.code, got.stderr)
	}
	var rows []string
	for line := range strings.Lines(got.stdout) {
		rows = append(rows, strings.Join(strings.Fields(line), " "))
	}
	want := []string{
		"SLOT IPV4 IPV6 MAC STATE ID",
		"0 192.0.2.10, 192.0.2.20 2001:db8:1::/64 02:00:00:00:00:01 READY nic-1",
		"1 - - 02:00:00:00:00:02 APPLYING nic-2",
		"2 - - DELETING nic-3",
	}
	if strings.Join(rows, "\n") != strings.Join(want, "\n") {
		t.Fatalf("table:\n%s", got.stdout)
	}

	requireText(t, "json", listInterfaces(t, api, "-o", "json").stdout, `"addressRange"`, `"reconciliation"`)

	// The other interfaces have no address plan yet, so there is nothing to enter for them.
	api.interfaces[0].GuestConfig = &networkv1.VmGuestNetworkConfig{Ipv4Address: "192.0.2.10", Ipv4PrefixLength: 24, Ipv4Gateway: "192.0.2.1", DnsServers: []string{"192.0.2.53", "192.0.2.54"}, Mtu: 1400,
		Ipv6Address: "2001:db8:1::10", Ipv6PrefixLength: 64, Ipv6Gateway: "2001:db8::1", Ipv6GatewayOnLink: true, Ipv4AliasAddresses: []string{"192.0.2.20", "192.0.2.21"}}
	table, settings, _ := strings.Cut(listInterfaces(t, api).stdout, "\nTo set up slot 0 by hand, in a system without cloud-init:\n")
	requireText(t, "table", table, "nic-1", "nic-3")
	if want := `IPv4 address:         192.0.2.10/24
IPv4 gateway:         192.0.2.1
More IPv4 addresses:  192.0.2.20/32, 192.0.2.21/32
IPv6 address:         2001:db8:1::10/64
IPv6 gateway:         2001:db8::1 (outside the address range: mark its route as on-link)
DNS servers:          192.0.2.53, 192.0.2.54
MTU:                  1400
DHCP:                 gives the IPv4 address, its gateway and the DNS servers, and nothing else
`; settings != want {
		t.Fatalf("settings:\n%s", settings)
	}
	api.interfaces[0].GuestConfig = &networkv1.VmGuestNetworkConfig{Ipv4Address: "192.0.2.10", Ipv4PrefixLength: 24, Ipv4Gateway: "192.0.2.1", DnsServers: []string{"192.0.2.53"}, Mtu: 1400}
	if got := listInterfaces(t, api).stdout; !strings.Contains(got, "IPv4 gateway") || strings.Contains(got, "IPv6 address") || strings.Contains(got, "More IPv4") {
		t.Fatalf("IPv4 only:\n%s", got)
	}

	requireText(t, "no interfaces", listInterfaces(t, &interfacesAPI{}).stdout, "No interfaces found")
}
