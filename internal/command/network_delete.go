package command

import (
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1"
	networkv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1/networkv1connect"
)

// A network is a subnet of a VPC, published in one datacenter. No single call deletes one: the VPC
// leaves the datacenter, which withdraws its unused networks there, and only then can the subnet and
// the VPC be deleted. What is already done is skipped, so a deletion that stopped halfway goes on when
// the command is run again.

const (
	membershipPresent = "PRESENT"
	membershipAbsent  = "ABSENT"
)

func newNetworkDeleteCommand(opts *rootOptions) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete NAME",
		Short: "Delete an unused network, with its subnet and VPC when nothing else uses them",
		Long: `Delete a network that no VM and no disk uses.

A network is a subnet of a VPC in one datacenter. Deleting it takes the VPC out of that datacenter,
then deletes the subnet and the VPC. Both stay when the VPC is attached in another datacenter, and
the VPC stays when it has other subnets. Nothing is deleted when the VPC has another network in the
same datacenter, because that one would go too.

The subnet can be deleted only after the VPC has left the datacenter. The command waits for that,
with or without --wait, for as long as --wait-timeout allows. If it stops before the end, run it
again with the name it printed, and it goes on where it stopped.`,
		Args: cobra.ExactArgs(1),
		Example: examples(`
  metalhost network delete app
  metalhost network delete organizations/acme/projects/demo/vpcs/ID/subnets/ID   # when it stopped halfway`),
		RunE: withClient(opts, (*commandContext).networkClient, func(cmd *cobra.Command, args []string, cc *commandContext, client networkv1connect.NetworkServiceClient) error {
			d, err := planNetworkDeletion(cmd, cc, client, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			if d.kept != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s.\n", d.kept)
			}
			if err := confirmDestructive(cmd, yes, "Delete", strings.Join(d.parts(), ", ")); err != nil {
				return err
			}
			return d.run(cmd, cc)
		}),
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation prompt")
	return cmd
}

// networkDeletion is what is left to delete.
type networkDeletion struct {
	client     networkv1connect.NetworkServiceClient
	subnetName string
	vpcName    string

	network    *networkv1.Network // nil when it is gone already
	detach     bool               // the VPC has not been told to leave the network's datacenter yet
	generation int64              // of the VPC there

	subnet    *networkv1.VpcSubnet // nil when it stays or is gone already
	deleteVPC bool
	kept      string // what stays, and why
}

// planNetworkDeletion reads what arg names, a network or its subnet, and what goes with it.
func planNetworkDeletion(cmd *cobra.Command, cc *commandContext, client networkv1connect.NetworkServiceClient, arg string) (*networkDeletion, error) {
	isSubnet := strings.Contains(arg, "/subnets/")
	project, _, _ := strings.Cut(arg, "/vpcs/")
	if !isSubnet {
		var full bool
		if project, _, full = strings.Cut(arg, "/networks/"); !full {
			if strings.Contains(arg, "/") {
				return nil, refuse("%q is neither a network (projects/P/networks/N) nor the subnet of one (projects/P/vpcs/V/subnets/S)", arg)
			}
			var err error
			if project, err = requireProject(cc, ""); err != nil {
				return nil, err
			}
		}
	}
	page, err := invokeList(cmd, client.ListNetworks, &networkv1.ListNetworksRequest{ProjectName: project, PageSize: 100}, true)
	if err != nil {
		return nil, err
	}
	networks := page.(*networkv1.ListNetworksResponse).GetNetworks()
	d := &networkDeletion{client: client, subnetName: arg}
	var found []string
	for _, n := range networks {
		if isSubnet && n.GetSubnetName() == arg || !isSubnet && lastSegment(n.GetName()) == lastSegment(arg) {
			found = append(found, n.GetName())
			d.network, d.detach = n, true
		}
	}
	switch {
	case len(found) > 1:
		return nil, refuse("nothing was deleted: this subnet is a network in more than one datacenter. Name one of them:\n%s", bullets(found))
	case d.network == nil && !isSubnet:
		return nil, &exitError{code: exitNotFound, message: fmt.Sprintf(
			"the network %s was not found. To go on with a deletion that stopped halfway, name the subnet instead", arg)}
	case d.network != nil:
		if d.subnetName = d.network.GetSubnetName(); d.subnetName == "" {
			return nil, refuse("nothing was deleted: the network %s belongs to no VPC, so it cannot be deleted here", d.network.GetName())
		}
	}
	d.vpcName, _, _ = strings.Cut(d.subnetName, "/subnets/")

	vpc, err := client.GetVpc(cmd.Context(), connect.NewRequest(&networkv1.GetVpcRequest{Name: d.vpcName}))
	if err != nil {
		return nil, err
	}
	var elsewhere []string
	for _, m := range vpc.Msg.GetVpc().GetDatacenters() {
		if d.network != nil && m.GetDatacenterName() == d.network.GetDatacenterName() {
			d.detach, d.generation = m.GetDesiredState() != membershipAbsent, m.GetGeneration()
		} else if m.GetDesiredState() == membershipPresent {
			elsewhere = append(elsewhere, m.GetDatacenterName())
		}
	}
	if d.detach {
		var others []string
		for _, n := range networks {
			if n != d.network && n.GetVpcName() == d.vpcName && n.GetDatacenterName() == d.network.GetDatacenterName() {
				others = append(others, n.GetName())
			}
		}
		if len(others) > 0 {
			return nil, refuse("nothing was deleted: the VPC %s has other networks in %s, and they would go too:\n%s\n"+
				"To delete all of them, detach the VPC with `metalhost vpc detach-datacenter`, then run `metalhost network delete` with the name of each subnet.",
				d.vpcName, d.network.GetDatacenterName(), bullets(others))
		}
	}

	page, err = invokeList(cmd, client.ListVpcSubnets, &networkv1.ListVpcSubnetsRequest{VpcName: d.vpcName, PageSize: 100}, true)
	if err != nil {
		return nil, err
	}
	otherSubnets := false
	for _, s := range page.(*networkv1.ListVpcSubnetsResponse).GetSubnets() {
		if s.GetName() == d.subnetName {
			d.subnet = s
		} else {
			otherSubnets = true
		}
	}
	switch {
	case len(elsewhere) > 0:
		d.kept = fmt.Sprintf("The VPC %s and its subnets stay: it is attached in %s", d.vpcName, strings.Join(elsewhere, ", "))
		if d.network == nil && d.subnet != nil {
			return nil, refuse("nothing was deleted. %s", d.kept)
		}
		d.subnet = nil
	case otherSubnets:
		d.kept = fmt.Sprintf("The VPC %s stays: it has other subnets", d.vpcName)
	default:
		d.deleteVPC = true
	}
	if len(d.parts()) == 0 {
		return nil, &exitError{code: exitNotFound, message: fmt.Sprintf("the subnet %s was not found", d.subnetName)}
	}
	return d, nil
}

func (d *networkDeletion) parts() []string {
	var out []string
	if d.network != nil {
		out = append(out, "network "+d.network.GetName())
	}
	if d.subnet != nil {
		out = append(out, "subnet "+d.subnetName)
	}
	if d.deleteVPC {
		out = append(out, "VPC "+d.vpcName)
	}
	return out
}

func (d *networkDeletion) run(cmd *cobra.Command, cc *commandContext) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	if d.network != nil {
		// Said before the request leaves: a process killed while it waits says nothing more.
		fmt.Fprintf(cmd.ErrOrStderr(), "Taking the VPC out of %s and waiting for that. If this stops, go on with\n  %s\n", d.network.GetDatacenterName(), d.again())
	}
	if d.detach {
		_, err := d.client.DetachVpcDatacenter(ctx, connect.NewRequest(&networkv1.DetachVpcDatacenterRequest{
			VpcName: d.vpcName, DatacenterName: d.network.GetDatacenterName(), ExpectedGeneration: d.generation,
			WithdrawUnusedNetworks: true, RequestId: newRequestID(),
		}))
		switch {
		case err != nil && !outcomeUnknown(err):
			return err // refused, and nothing was changed
		case err != nil:
			return d.unfinished(err)
		}
	}
	vpc, err := d.waitDetached(cmd, cc)
	if err != nil {
		return d.unfinished(err)
	}
	if d.network != nil {
		fmt.Fprintf(out, "Deleted network %s\n", d.network.GetName())
	}
	if d.subnet != nil {
		if _, err := d.client.DeleteVpcSubnet(ctx, connect.NewRequest(&networkv1.DeleteVpcSubnetRequest{
			Name: d.subnetName, ExpectedVersion: d.subnet.GetVersion(), RequestId: newRequestID(),
		})); err != nil {
			return d.unfinished(err)
		}
		fmt.Fprintf(out, "Deleted subnet %s\n", d.subnetName)
	}
	if d.deleteVPC {
		if _, err := d.client.DeleteVpc(ctx, connect.NewRequest(&networkv1.DeleteVpcRequest{
			Name: d.vpcName, ExpectedVersion: vpc.GetVersion(), RequestId: newRequestID(),
		})); err != nil {
			return d.unfinished(err)
		}
		fmt.Fprintf(out, "Deleted VPC %s\n", d.vpcName)
	}
	return nil
}

// waitDetached waits until the VPC has left every datacenter it was told to leave. Before that, the API
// refuses to delete the subnet.
func (d *networkDeletion) waitDetached(cmd *cobra.Command, cc *commandContext) (*networkv1.Vpc, error) {
	started := time.Now()
	for {
		resp, err := d.client.GetVpc(cmd.Context(), connect.NewRequest(&networkv1.GetVpcRequest{Name: d.vpcName}))
		if err != nil {
			return nil, err
		}
		vpc := resp.Msg.GetVpc()
		leaving := ""
		for _, m := range vpc.GetDatacenters() {
			if m.GetDesiredState() == membershipAbsent && m.GetObservedGeneration() < m.GetGeneration() {
				leaving = m.GetDatacenterName()
			}
		}
		if leaving == "" {
			return vpc, nil
		}
		if limit := cc.root.waitTimeout; limit > 0 && time.Since(started) > limit {
			return nil, fmt.Errorf("timed out after %s waiting for the VPC to leave %s", limit, leaving)
		}
		time.Sleep(waitPoll)
	}
}

// unfinished says how to go on with a deletion that stopped after its first change.
func (d *networkDeletion) unfinished(err error) error {
	return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
		"the deletion is not finished: %s.\nTo go on, run `%s`", strings.TrimSuffix(errorText(err), "."), d.again())}
}

// again is the command that goes on with the deletion. Once the network is gone, only its subnet still
// leads to what is left.
func (d *networkDeletion) again() string {
	if d.subnet == nil && !d.deleteVPC {
		return "metalhost network delete " + d.network.GetName()
	}
	return "metalhost network delete " + d.subnetName
}
