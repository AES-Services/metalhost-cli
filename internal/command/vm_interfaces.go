package command

import (
	"io"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"

	"github.com/AES-Services/metalhost-cli/internal/output"
)

// writeRPCResult prints the answer of a generic command. The generic table has no place for a list
// inside a row, and the addresses of a VM's interfaces are one, so that answer has its own table.
func writeRPCResult(w io.Writer, cc *commandContext, msg proto.Message) error {
	var interfaces networkv1.GetVmNetworkInterfacesResponse
	if !cc.tableFormat() || msg.ProtoReflect().Descriptor().FullName() != interfaces.ProtoReflect().Descriptor().FullName() {
		return output.Write(w, cc.profile.Format, msg)
	}
	raw, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	if err := proto.Unmarshal(raw, &interfaces); err != nil {
		return err
	}
	if len(interfaces.GetInterfaces()) == 0 {
		return output.Write(w, cc.profile.Format, msg)
	}
	var rows [][]string
	for _, nic := range interfaces.GetInterfaces() {
		v4, v6 := interfaceAddresses(nic)
		rows = append(rows, []string{strconv.Itoa(int(nic.GetSlot())), v4, v6, nic.GetMacAddress(), interfaceState(nic), nic.GetId()})
	}
	return output.WriteRows(w, []string{"SLOT", "IPV4", "IPV6", "MAC", "STATE", "ID"}, rows, "")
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
