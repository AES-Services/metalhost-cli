package command

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"

	quotav1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/quota/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/quota/v1/quotav1connect"
)

type quotaAPI struct {
	quotav1connect.UnimplementedQuotaServiceHandler
}

func (quotaAPI) GetMyQuotas(_ context.Context, r *connect.Request[quotav1.GetMyQuotasRequest]) (*connect.Response[quotav1.GetMyQuotasResponse], error) {
	return connect.NewResponse(&quotav1.GetMyQuotasResponse{ProjectName: r.Msg.GetProjectName(), Quotas: []*quotav1.ProjectQuotaUsage{{QuotaKey: "compute.vm.vcpus", EffectiveLimit: 64, CurrentUsage: 12}}}), nil
}

func TestQuotaList(t *testing.T) {
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_ORGANIZATION", "METALHOST_PROJECT", "METALHOST_REGION", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	mux := http.NewServeMux()
	mux.Handle(quotav1connect.NewQuotaServiceHandler(quotaAPI{}))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	if cmd := findCommand(NewRootCommand(), "quota", "list"); cmd == nil {
		t.Fatal("no command quota list")
	}
	for _, args := range []string{"quota --project projects/p", "quota list --project projects/p"} {
		got := runCLI(t, "", append([]string{"--endpoint", server.URL, "-o", "json"}, strings.Fields(args)...)...)
		if got.code != 0 {
			t.Fatalf("%s: code %d:\n%s", args, got.code, got.stderr)
		}
		requireText(t, args, got.stdout, "projects/p", "compute.vm.vcpus", "64", "12")
	}
}
