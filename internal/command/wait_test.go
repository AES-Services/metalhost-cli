package command

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	networkv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/network/v1/networkv1connect"
	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/ops/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/ops/v1/opsv1connect"
)

// waitAPI answers with an operation that is running for the first two reads.
type waitAPI struct {
	networkv1connect.UnimplementedNetworkServiceHandler
	opsv1connect.UnimplementedOperationsServiceHandler
	end   opsv1.State
	reads int
}

func (a *waitAPI) AttachVpcSubnet(context.Context, *connect.Request[networkv1.AttachVpcSubnetRequest]) (*connect.Response[networkv1.AttachVpcSubnetResponse], error) {
	return connect.NewResponse(&networkv1.AttachVpcSubnetResponse{OperationName: "operations/attach"}), nil
}

func (a *waitAPI) CreateNetwork(context.Context, *connect.Request[networkv1.CreateNetworkRequest]) (*connect.Response[networkv1.CreateNetworkResponse], error) {
	return connect.NewResponse(&networkv1.CreateNetworkResponse{Network: &networkv1.Network{Name: "networks/new"}, OperationName: "operations/create"}), nil
}

func (a *waitAPI) GetOperation(_ context.Context, r *connect.Request[opsv1.GetOperationRequest]) (*connect.Response[opsv1.GetOperationResponse], error) {
	a.reads++
	state := opsv1.State_STATE_RUNNING
	if a.reads > 2 {
		state = a.end
	}
	return connect.NewResponse(&opsv1.GetOperationResponse{Operation: &opsv1.Operation{Name: r.Msg.GetName(), State: state}}), nil
}

// A response can name its operation without carrying it. --wait waits for that one too, and a
// resource that was created is still what is printed: the next command needs its name.
func TestWaitForAnOperationThatIsOnlyNamed(t *testing.T) {
	attach := []string{"vpc", "subnet", "attach", "--file", "-"}
	create := []string{"network", "create", "--project", "projects/p", "--subnet", "projects/p/vpcs/v/subnets/s"}
	const done, failed = opsv1.State_STATE_SUCCEEDED, opsv1.State_STATE_FAILED
	for _, tc := range []struct {
		name  string
		args  []string
		wait  bool
		end   opsv1.State
		reads int
		want  string
		not   string
	}{
		{"only an operation", attach, true, done, 3, "STATE_SUCCEEDED", ""},
		{"only an operation, not waiting", attach, false, done, 0, "operations/attach", "STATE_"},
		{"a resource", create, true, done, 3, "networks/new", "STATE_"},
		{"a resource whose operation failed", create, true, failed, 3, "STATE_FAILED", "networks/new"},
		{"a resource, not waiting", create, false, done, 0, "networks/new", "STATE_"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_PROJECT", "METALHOST_FORMAT"} {
				t.Setenv(key, "")
			}
			saved := waitPoll
			waitPoll = time.Millisecond
			t.Cleanup(func() { waitPoll = saved })
			api := &waitAPI{end: tc.end}
			mux := http.NewServeMux()
			mux.Handle(networkv1connect.NewNetworkServiceHandler(api))
			mux.Handle(opsv1connect.NewOperationsServiceHandler(api))
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)
			args := append([]string{"--endpoint", server.URL, "--format", "json", "--region", "datacenters/d"}, tc.args...)
			if tc.wait {
				args = append(args, "--wait")
			}
			got := runCLI(t, `{"subnet_name":"projects/p/vpcs/v/subnets/s","request_id":"11111111-1111-4111-8111-111111111111"}`, args...)
			wantCode := 0
			if tc.wait && tc.end == failed {
				wantCode = exitGeneric
			}
			if got.code != wantCode || api.reads != tc.reads || !strings.Contains(got.stdout, tc.want) || tc.not != "" && strings.Contains(got.stdout, tc.not) {
				t.Fatalf("exit %d, %d reads of the operation, want %d:\n%s%s", got.code, api.reads, tc.reads, got.stdout, got.stderr)
			}
		})
	}
}
