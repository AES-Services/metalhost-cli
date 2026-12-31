package command

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	monitoringv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/monitoring/v1"
	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"

	"github.com/AES-Services/metalhost-cli/internal/output"
)

// writeRPCResult prints the answer of a generic command. The generic table has no place for a list
// inside a row, nor for a second list, so an answer that has one gets its own tables.
func writeRPCResult(cc *commandContext, msg proto.Message) error {
	var interfaces networkv1.GetVmNetworkInterfacesResponse
	var metrics monitoringv1.ListMetricDescriptorsResponse
	switch {
	case !cc.tableFormat():
	case readAs(msg, &interfaces) && len(interfaces.GetInterfaces()) > 0:
		return writeInterfaces(cc.root.stdout(), &interfaces)
	case readAs(msg, &metrics) && len(metrics.GetLoadBalancerMetrics()) > 0:
		return writeMetrics(cc.root.stdout(), &metrics)
	}
	return cc.write(msg)
}

// readAs copies the answer of a generic command into the SDK's type for it, if that is what it is.
func readAs(msg, into proto.Message) bool {
	if msg.ProtoReflect().Descriptor().FullName() != into.ProtoReflect().Descriptor().FullName() {
		return false
	}
	raw, err := proto.Marshal(msg)
	return err == nil && proto.Unmarshal(raw, into) == nil
}

// writeMetrics prints the metrics of VMs and then those of load balancers, which only PromQL takes.
func writeMetrics(w io.Writer, metrics *monitoringv1.ListMetricDescriptorsResponse) error {
	if err := output.Write(w, "table", &monitoringv1.ListMetricDescriptorsResponse{Metrics: metrics.GetMetrics()}); err != nil {
		return err
	}
	fmt.Fprint(w, "\nLoad balancer metrics, for `metalhost monitoring promql` and Grafana (`metalhost monitoring query` does not take them):\n")
	var rows [][]string
	for _, m := range metrics.GetLoadBalancerMetrics() {
		rows = append(rows, []string{m.GetId(), m.GetDescription()})
	}
	return output.WriteRows(w, []string{"ID", "DESCRIPTION"}, rows, "")
}

func writeInterfaces(w io.Writer, interfaces *networkv1.GetVmNetworkInterfacesResponse) error {
	var rows [][]string
	for _, nic := range interfaces.GetInterfaces() {
		v4, v6 := interfaceAddresses(nic)
		rows = append(rows, []string{strconv.Itoa(int(nic.GetSlot())), v4, v6, nic.GetMacAddress(), interfaceState(nic), nic.GetId()})
	}
	if err := output.WriteRows(w, []string{"SLOT", "IPV4", "IPV6", "MAC", "STATE", "ID"}, rows, ""); err != nil {
		return err
	}
	for _, nic := range interfaces.GetInterfaces() {
		if nic.GetGuestConfig() == nil {
			continue
		}
		fmt.Fprintf(w, "\nTo set up slot %d by hand, in a system without cloud-init:\n", nic.GetSlot())
		if err := output.WritePairs(w, guestSettings(nic.GetGuestConfig())); err != nil {
			return err
		}
	}
	return nil
}

// guestSettings are what somebody enters in the network settings of an operating system.
func guestSettings(c *networkv1.VmGuestNetworkConfig) [][2]string {
	pairs := [][2]string{
		{"IPv4 address", fmt.Sprintf("%s/%d", c.GetIpv4Address(), c.GetIpv4PrefixLength())},
		{"IPv4 gateway", c.GetIpv4Gateway()},
	}
	if more := c.GetIpv4AliasAddresses(); len(more) > 0 {
		pairs = append(pairs, [2]string{"More IPv4 addresses", strings.Join(more, "/32, ") + "/32"})
	}
	if c.GetIpv6Address() != "" {
		gateway := c.GetIpv6Gateway()
		if c.GetIpv6GatewayOnLink() {
			gateway += " (outside the address range: mark its route as on-link)"
		}
		pairs = append(pairs, [2]string{"IPv6 address", fmt.Sprintf("%s/%d", c.GetIpv6Address(), c.GetIpv6PrefixLength())}, [2]string{"IPv6 gateway", gateway})
	}
	return append(pairs,
		[2]string{"DNS servers", strings.Join(c.GetDnsServers(), ", ")},
		[2]string{"MTU", strconv.Itoa(int(c.GetMtu()))},
		[2]string{"DHCP", "gives the IPv4 address, its gateway and the DNS servers, and nothing else"},
	)
}

// interfaceAddresses are an interface's private IPv4 addresses, the main one first, and its IPv6 range.
func interfaceAddresses(nic *networkv1.VmNetworkInterface) (v4, v6 string) {
	var first, more, ranges []string
	for _, a := range nic.GetAddresses() {
		switch address := strings.TrimSuffix(a.GetAddressRange(), "/32"); {
		case strings.Contains(address, ":"):
			ranges = append(ranges, address)
		case a.GetRole() == "PRIMARY_IPV4":
			first = append(first, address)
		default:
			more = append(more, address)
		}
	}
	text := func(addresses []string) string {
		if len(addresses) == 0 {
			return "-"
		}
		return strings.Join(addresses, ", ")
	}
	return text(append(first, more...)), text(ranges)
}

// interfaceState says whether the interface is set up as it was last asked for, in the web app's words
// for its other network resources. A VPC that is ready says nothing about one interface in it.
func interfaceState(nic *networkv1.VmNetworkInterface) string {
	switch {
	case nic.GetDesiredState() == "ABSENT":
		return "DELETING"
	case nic.GetObservedGeneration() == nic.GetGeneration():
		return "READY"
	default:
		return "APPLYING"
	}
}
