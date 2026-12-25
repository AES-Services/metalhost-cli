package command

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1/networkv1connect"
)

const (
	testNetwork = "projects/p/networks/app"
	testVPC     = "projects/p/vpcs/v-1"
	testSubnet  = testVPC + "/subnets/s-1"
	testDC      = "datacenters/a"
)

// networkAPI is a fake API with one VPC. It keeps the order the real one asks for: the subnet can be
// deleted once the VPC has left, and the VPC once it has no subnet.
type networkAPI struct {
	networkv1connect.UnimplementedNetworkServiceHandler

	networks []*networkv1.Network
	vpc      *networkv1.Vpc // nil once deleted
	subnets  []*networkv1.VpcSubnet
	reads    int // how often the VPC is read until it has left

	calls      []string // changes only
	detached   *networkv1.DetachVpcDatacenterRequest
	requestIDs []string
	// fail answers the change of that name with an error; lost makes the change all the same.
	fail map[string]error
	lost bool
}

func newNetworkAPI() *networkAPI {
	return &networkAPI{
		networks: []*networkv1.Network{{Name: testNetwork, VpcName: testVPC, SubnetName: testSubnet, DatacenterName: testDC}},
		vpc: &networkv1.Vpc{Name: testVPC, Version: 4, Datacenters: []*networkv1.VpcDatacenterMembership{
			{DatacenterName: testDC, DesiredState: "PRESENT", Generation: 7, ObservedGeneration: 7}}},
		subnets: []*networkv1.VpcSubnet{{Name: testSubnet, VpcName: testVPC, Version: 2}},
		reads:   2,
	}
}

// change records a change and says whether it is made and what is answered.
func (a *networkAPI) change(name, requestID string) (bool, error) {
	a.calls = append(a.calls, name)
	a.requestIDs = append(a.requestIDs, requestID)
	err := a.fail[name]
	return err == nil || a.lost, err
}

func (a *networkAPI) leaving() *networkv1.VpcDatacenterMembership {
	for _, m := range a.vpc.GetDatacenters() {
		if m.GetObservedGeneration() < m.GetGeneration() {
			return m
		}
	}
	return nil
}

func (a *networkAPI) ListNetworks(_ context.Context, r *connect.Request[networkv1.ListNetworksRequest]) (*connect.Response[networkv1.ListNetworksResponse], error) {
	if r.Msg.GetProjectName() != "projects/p" {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such project"))
	}
	// One network a page, so a caller that reads only the first is caught.
	at := len(r.Msg.GetPageToken())
	resp := &networkv1.ListNetworksResponse{}
	if at < len(a.networks) {
		resp.Networks = a.networks[at : at+1]
	}
	if at+1 < len(a.networks) {
		resp.NextPageToken = strings.Repeat("x", at+1)
	}
	return connect.NewResponse(resp), nil
}

func (a *networkAPI) GetVpc(context.Context, *connect.Request[networkv1.GetVpcRequest]) (*connect.Response[networkv1.GetVpcResponse], error) {
	if a.vpc == nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("private-network resource not found"))
	}
	if m := a.leaving(); m != nil {
		if a.reads--; a.reads == 0 {
			m.ObservedGeneration = m.Generation
			a.networks = slices.DeleteFunc(a.networks, func(n *networkv1.Network) bool { return n.GetDatacenterName() == m.GetDatacenterName() })
		}
	}
	return connect.NewResponse(&networkv1.GetVpcResponse{Vpc: a.vpc}), nil
}

func (a *networkAPI) ListVpcSubnets(context.Context, *connect.Request[networkv1.ListVpcSubnetsRequest]) (*connect.Response[networkv1.ListVpcSubnetsResponse], error) {
	return connect.NewResponse(&networkv1.ListVpcSubnetsResponse{Subnets: a.subnets}), nil
}

func (a *networkAPI) DetachVpcDatacenter(_ context.Context, r *connect.Request[networkv1.DetachVpcDatacenterRequest]) (*connect.Response[networkv1.DetachVpcDatacenterResponse], error) {
	made, err := a.change("detach", r.Msg.GetRequestId())
	if made {
		a.detached = r.Msg
		for _, m := range a.vpc.Datacenters {
			if m.GetDatacenterName() == r.Msg.GetDatacenterName() {
				if m.GetDesiredState() != "PRESENT" || m.GetGeneration() != r.Msg.GetExpectedGeneration() {
					return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("already detaching"))
				}
				m.DesiredState, m.Generation = "ABSENT", m.Generation+1
			}
		}
	}
	return connect.NewResponse(&networkv1.DetachVpcDatacenterResponse{OperationName: "operations/1"}), err
}

func (a *networkAPI) DeleteVpcSubnet(_ context.Context, r *connect.Request[networkv1.DeleteVpcSubnetRequest]) (*connect.Response[networkv1.DeleteVpcSubnetResponse], error) {
	made, err := a.change("subnet", r.Msg.GetRequestId())
	if made {
		at := slices.IndexFunc(a.subnets, func(s *networkv1.VpcSubnet) bool { return s.GetName() == r.Msg.GetName() })
		if at < 0 || a.subnets[at].GetVersion() != r.Msg.GetExpectedVersion() || a.leaving() != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("this subnet cannot be deleted"))
		}
		a.subnets = slices.Delete(a.subnets, at, at+1)
	}
	return connect.NewResponse(&networkv1.DeleteVpcSubnetResponse{}), err
}

func (a *networkAPI) DeleteVpc(_ context.Context, r *connect.Request[networkv1.DeleteVpcRequest]) (*connect.Response[networkv1.DeleteVpcResponse], error) {
	made, err := a.change("vpc", r.Msg.GetRequestId())
	if made {
		if len(a.subnets) > 0 || a.vpc.GetVersion() != r.Msg.GetExpectedVersion() {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("this VPC cannot be deleted"))
		}
		a.vpc = nil
	}
	return connect.NewResponse(&networkv1.DeleteVpcResponse{}), err
}

func runNetworkDelete(t *testing.T, api *networkAPI, answer string, args ...string) cliResult {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_PROJECT", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	saved := waitPoll
	waitPoll = time.Millisecond
	defer func() { waitPoll = saved }()
	mux := http.NewServeMux()
	mux.Handle(networkv1connect.NewNetworkServiceHandler(api))
	server := httptest.NewServer(mux)
	defer server.Close()
	return runCLI(t, answer, append([]string{"--endpoint", server.URL, "network", "delete"}, args...)...)
}

func TestNetworkDelete(t *testing.T) {
	for _, name := range [][]string{{testNetwork}, {"app", "--project", "projects/p"}, {testSubnet}} {
		api := newNetworkAPI()
		got := runNetworkDelete(t, api, "y\n", name...)
		if got.code != 0 || strings.Join(api.calls, " ") != "detach subnet vpc" || api.vpc != nil {
			t.Fatalf("%v: code %d, calls %v:\n%s", name, got.code, api.calls, got.stderr)
		}
		requireText(t, "stderr", got.stderr, "Delete network "+testNetwork+", subnet "+testSubnet+", VPC "+testVPC+" — this is irreversible. Continue? [y/N]")
		if want := "Deleted network " + testNetwork + "\nDeleted subnet " + testSubnet + "\nDeleted VPC " + testVPC + "\n"; got.stdout != want {
			t.Fatalf("stdout:\n%swant:\n%s", got.stdout, want)
		}
		if r := api.detached; r.GetVpcName() != testVPC || r.GetDatacenterName() != testDC || r.GetExpectedGeneration() != 7 || !r.GetWithdrawUnusedNetworks() {
			t.Fatalf("detached %v", r)
		}
		slices.Sort(api.requestIDs)
		if ids := slices.Compact(api.requestIDs); len(ids) != 3 || ids[0] == "" {
			t.Fatalf("request IDs %v", ids)
		}
		if got = runNetworkDelete(t, api, "", append(name, "--yes")...); got.code != 5 {
			t.Fatalf("%v again: code %d:\n%s", name, got.code, got.stderr)
		}
	}
}

// Whatever a deletion stops at, the command it prints finishes it, and nothing is asked for twice.
func TestNetworkDeleteGoesOnWhereItStopped(t *testing.T) {
	next := regexp.MustCompile("`metalhost network delete (.+)`")
	for _, tc := range []struct {
		name, at string
		lost     bool
		code     int
		again    string
	}{
		{"the detach does not arrive", "detach", false, 6, "detach subnet vpc"},
		{"the answer to the detach is lost", "detach", true, 6, "subnet vpc"},
		{"the wait takes too long", "", false, 1, "subnet vpc"},
		{"the subnet is refused", "subnet", false, 6, "subnet vpc"},
		{"the answer about the subnet is lost", "subnet", true, 6, "vpc"},
		{"the VPC is refused", "vpc", false, 6, "vpc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newNetworkAPI()
			args := []string{testNetwork, "--yes"}
			if tc.at == "" {
				api.reads = 1 << 30
				args = append(args, "--wait-timeout", "20ms")
			} else {
				api.lost = tc.lost
				api.fail = map[string]error{tc.at: connect.NewError(connect.CodeUnavailable, errors.New("no answer"))}
			}
			got := runNetworkDelete(t, api, "", args...)
			command := next.FindStringSubmatch(got.stderr)
			if got.code != tc.code || command == nil {
				t.Fatalf("code %d:\n%s", got.code, got.stderr)
			}
			requireText(t, "stderr", got.stderr, "the deletion is not finished")
			if tc.at == "" {
				requireText(t, "stderr", got.stderr, "timed out after 20ms waiting for the VPC to leave "+testDC)
			}

			api.calls, api.fail, api.reads = nil, nil, 2
			got = runNetworkDelete(t, api, "", command[1], "--yes")
			if got.code != 0 || strings.Join(api.calls, " ") != tc.again || api.vpc != nil {
				t.Fatalf("again: code %d, calls %v:\n%s", got.code, api.calls, got.stderr)
			}
		})
	}
}

func TestNetworkDeleteKeepsWhatIsInUse(t *testing.T) {
	other := &networkv1.VpcDatacenterMembership{DatacenterName: "datacenters/b", DesiredState: "PRESENT", Generation: 1, ObservedGeneration: 1}
	for _, tc := range []struct {
		name  string
		setup func(*networkAPI)
		calls string
		want  string
	}{
		{"another subnet", func(a *networkAPI) {
			a.subnets = append(a.subnets, &networkv1.VpcSubnet{Name: testVPC + "/subnets/s-2", Version: 1})
		}, "detach subnet", "The VPC " + testVPC + " stays: it has other subnets."},
		{"another datacenter", func(a *networkAPI) { a.vpc.Datacenters = append(a.vpc.Datacenters, other) },
			"detach", "The VPC " + testVPC + " and its subnets stay: it is attached in datacenters/b."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newNetworkAPI()
			tc.setup(api)
			got := runNetworkDelete(t, api, "", testNetwork, "--yes")
			if got.code != 0 || strings.Join(api.calls, " ") != tc.calls || api.vpc == nil {
				t.Fatalf("code %d, calls %v:\n%s", got.code, api.calls, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
			requireText(t, "stdout", got.stdout, "Deleted network "+testNetwork)
		})
	}
}

func TestNetworkDeleteRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*networkAPI)
		arg    string
		answer string
		code   int
		calls  int
		want   string
	}{
		{"declined", nil, testNetwork, "n\n", 1, 0, "aborted"},
		{"no answer", nil, testNetwork, "", 1, 0, "aborted"},
		{"an unknown network", nil, "projects/p/networks/typo", "y\n", 5, 0, "the network projects/p/networks/typo was not found"},
		{"an unknown subnet", func(a *networkAPI) {
			a.networks, a.subnets = nil, []*networkv1.VpcSubnet{{Name: testVPC + "/subnets/s-2"}}
		}, testSubnet, "y\n", 5, 0, "was not found"},
		{"a VPC", nil, testVPC, "y\n", 2, 0, "neither a network"},
		{"a network without a VPC", func(a *networkAPI) { a.networks[0].VpcName, a.networks[0].SubnetName = "", "" }, testNetwork, "y\n", 2, 0, "belongs to no VPC"},
		{"another network would go too", func(a *networkAPI) {
			a.networks = append(a.networks, &networkv1.Network{Name: "projects/p/networks/db", VpcName: testVPC, SubnetName: testVPC + "/subnets/s-2", DatacenterName: testDC})
		}, testNetwork, "y\n", 2, 0, "projects/p/networks/db"},
		{"a subnet still attached without a network", func(a *networkAPI) { a.networks = nil }, testSubnet, "y\n", 2, 0, "it is attached in " + testDC},
		{"a VM uses it", func(a *networkAPI) {
			a.fail = map[string]error{"detach": connect.NewError(connect.CodeFailedPrecondition, errors.New("networks still have VMs: web-1"))}
		}, testNetwork, "y\n", 2, 1, "networks still have VMs: web-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newNetworkAPI()
			if tc.setup != nil {
				tc.setup(api)
			}
			got := runNetworkDelete(t, api, tc.answer, tc.arg)
			if got.code != tc.code || len(api.calls) != tc.calls || got.stdout != "" {
				t.Fatalf("code %d, calls %v:\n%s%s", got.code, api.calls, got.stdout, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
			if strings.Contains(got.stderr, "not finished") {
				t.Fatalf("nothing was changed, and still:\n%s", got.stderr)
			}
		})
	}
}
