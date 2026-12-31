package command

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/AES-Services/metalhost-cli/internal/config"
	catalogv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1/catalogv1connect"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/iam/v1/iamv1connect"
	projectv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1/projectv1connect"
	supportv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/support/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/support/v1/supportv1connect"
	webhooksv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/webhooks/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/metalhost/webhooks/v1/webhooksv1connect"
)

const (
	accountEndpoint = "https://api.example.test"
	accountKey      = "session-of-the-test"
)

// accountAPI is a fake API with one account, as it is once its email address is confirmed. Every
// request is recorded. Like the real API, it answers the removal of something that does not exist as
// if it had been removed.
type accountAPI struct {
	iamv1connect.UnimplementedIamServiceHandler
	catalogv1connect.UnimplementedCatalogServiceHandler
	projectv1connect.UnimplementedProjectServiceHandler
	webhooksv1connect.UnimplementedWebhooksServiceHandler
	supportv1connect.UnimplementedSupportServiceHandler

	hosts    []string
	requests []any

	mfa            bool
	browserSignIn  bool
	noProjects     bool // nobody in the organization may make one
	noDatacenters  bool // the list fails
	orgs           []string
	defaultProject string
	projects       []*projectv1.Project
}

// sent returns the recorded requests of one type.
func sent[T any](a *accountAPI) []T {
	var out []T
	for _, r := range a.requests {
		if m, ok := r.(T); ok {
			out = append(out, m)
		}
	}
	return out
}

// changes returns the names of the recorded requests that are not only questions.
func (a *accountAPI) changes() []string {
	var out []string
	for _, r := range a.requests {
		name := strings.TrimSuffix(string(r.(proto.Message).ProtoReflect().Descriptor().Name()), "Request")
		if !strings.HasPrefix(name, "List") && !strings.HasPrefix(name, "Get") {
			out = append(out, name)
		}
	}
	return out
}

func (a *accountAPI) Login(_ context.Context, r *connect.Request[iamv1.LoginRequest]) (*connect.Response[iamv1.LoginResponse], error) {
	if a.mfa {
		return connect.NewResponse(&iamv1.LoginResponse{MfaChallengeToken: "challenge"}), nil
	}
	return connect.NewResponse(&iamv1.LoginResponse{Secret: accountKey, Principal: "users/a"}), nil
}

func (a *accountAPI) SubmitMFAChallenge(_ context.Context, r *connect.Request[iamv1.SubmitMFAChallengeRequest]) (*connect.Response[iamv1.SubmitMFAChallengeResponse], error) {
	if r.Msg.GetChallengeToken() != "challenge" || (r.Msg.GetTotpCode() != "123456" && r.Msg.GetRecoveryCode() != "a-recovery-code") {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("invalid code"))
	}
	return connect.NewResponse(&iamv1.SubmitMFAChallengeResponse{Secret: accountKey, Principal: "users/a"}), nil
}

func (a *accountAPI) StartOidcLogin(_ context.Context, r *connect.Request[iamv1.StartOidcLoginRequest]) (*connect.Response[iamv1.StartOidcLoginResponse], error) {
	if !a.browserSignIn {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("redirect_uri is not permitted"))
	}
	return connect.NewResponse(&iamv1.StartOidcLoginResponse{AuthorizeUrl: "https://provider.example.test/authorize?to=" + r.Msg.GetRedirectUri(), State: "state"}), nil
}

func (a *accountAPI) CompleteOidcLogin(context.Context, *connect.Request[iamv1.CompleteOidcLoginRequest]) (*connect.Response[iamv1.CompleteOidcLoginResponse], error) {
	return connect.NewResponse(&iamv1.CompleteOidcLoginResponse{Secret: accountKey, Principal: "users/a"}), nil
}

func (a *accountAPI) LinkOidcProvider(context.Context, *connect.Request[iamv1.LinkOidcProviderRequest]) (*connect.Response[iamv1.LinkOidcProviderResponse], error) {
	return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("redirect_uri is not permitted"))
}

func (a *accountAPI) GetCallerIdentity(_ context.Context, r *connect.Request[iamv1.GetCallerIdentityRequest]) (*connect.Response[iamv1.GetCallerIdentityResponse], error) {
	if r.Header().Get("Authorization") != "Bearer "+accountKey {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("log in first"))
	}
	return connect.NewResponse(&iamv1.GetCallerIdentityResponse{Principal: "users/a", DefaultProject: a.defaultProject, AccessibleOrganizations: a.orgs}), nil
}

func (a *accountAPI) ListDatacenters(context.Context, *connect.Request[catalogv1.ListDatacentersRequest]) (*connect.Response[catalogv1.ListDatacentersResponse], error) {
	if a.noDatacenters {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("try again later"))
	}
	return connect.NewResponse(&catalogv1.ListDatacentersResponse{}), nil
}

// A list without an organization is every project there is, which customers may not see.
func (a *accountAPI) ListProjects(_ context.Context, r *connect.Request[projectv1.ListProjectsRequest]) (*connect.Response[projectv1.ListProjectsResponse], error) {
	if r.Msg.GetParent() == "" {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("not allowed"))
	}
	out := &projectv1.ListProjectsResponse{}
	for _, p := range a.projects {
		if p.GetParent() == r.Msg.GetParent() {
			out.Projects = append(out.Projects, p)
		}
	}
	return connect.NewResponse(out), nil
}

func (a *accountAPI) CreateProject(_ context.Context, r *connect.Request[projectv1.CreateProjectRequest]) (*connect.Response[projectv1.CreateProjectResponse], error) {
	if a.noProjects {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("only an administrator makes projects"))
	}
	if r.Msg.GetDisplayName() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("display_name is required"))
	}
	return connect.NewResponse(&projectv1.CreateProjectResponse{Project: &projectv1.Project{
		Name: r.Msg.GetParent() + "/projects/" + lastSegment(r.Msg.GetName()), DisplayName: r.Msg.GetDisplayName(),
	}}), nil
}

func (a *accountAPI) CreateWorkspace(_ context.Context, r *connect.Request[iamv1.CreateWorkspaceRequest]) (*connect.Response[iamv1.CreateWorkspaceResponse], error) {
	return connect.NewResponse(&iamv1.CreateWorkspaceResponse{OrganizationName: "organizations/" + r.Msg.GetSlug()}), nil
}

func (a *accountAPI) CreateApiKey(context.Context, *connect.Request[iamv1.CreateApiKeyRequest]) (*connect.Response[iamv1.CreateApiKeyResponse], error) {
	return connect.NewResponse(&iamv1.CreateApiKeyResponse{ApiKey: &iamv1.ApiKey{Name: "api-keys/1"}, Secret: "the-secret"}), nil
}

func (a *accountAPI) RotateApiKey(_ context.Context, r *connect.Request[iamv1.RotateApiKeyRequest]) (*connect.Response[iamv1.RotateApiKeyResponse], error) {
	return connect.NewResponse(&iamv1.RotateApiKeyResponse{NewApiKey: &iamv1.ApiKey{Name: "api-keys/2"}, NewSecret: "the-secret", RevokedKeyPrefix: r.Msg.GetKeyPrefix()}), nil
}

func (a *accountAPI) RevokeApiKey(context.Context, *connect.Request[iamv1.RevokeApiKeyRequest]) (*connect.Response[iamv1.RevokeApiKeyResponse], error) {
	return connect.NewResponse(&iamv1.RevokeApiKeyResponse{}), nil
}

func (a *accountAPI) Logout(context.Context, *connect.Request[iamv1.LogoutRequest]) (*connect.Response[iamv1.LogoutResponse], error) {
	return connect.NewResponse(&iamv1.LogoutResponse{}), nil
}

func (a *accountAPI) RevokeAllOtherSessions(context.Context, *connect.Request[iamv1.RevokeAllOtherSessionsRequest]) (*connect.Response[iamv1.RevokeAllOtherSessionsResponse], error) {
	return connect.NewResponse(&iamv1.RevokeAllOtherSessionsResponse{RevokedCount: 2}), nil
}

func (a *accountAPI) ListMFADevices(context.Context, *connect.Request[iamv1.ListMFADevicesRequest]) (*connect.Response[iamv1.ListMFADevicesResponse], error) {
	return connect.NewResponse(&iamv1.ListMFADevicesResponse{MfaDevices: []*iamv1.MFADevice{{Name: "mfa-devices/1", DisplayName: "phone", State: "ACTIVE"}}}), nil
}

func (a *accountAPI) VerifyMFAEnrollment(context.Context, *connect.Request[iamv1.VerifyMFAEnrollmentRequest]) (*connect.Response[iamv1.VerifyMFAEnrollmentResponse], error) {
	return connect.NewResponse(&iamv1.VerifyMFAEnrollmentResponse{Device: &iamv1.MFADevice{Name: "mfa-devices/1"}, RecoveryCodes: []string{"code-1", "code-2"}}), nil
}

func (a *accountAPI) RevokeMFADevice(context.Context, *connect.Request[iamv1.RevokeMFADeviceRequest]) (*connect.Response[iamv1.RevokeMFADeviceResponse], error) {
	return connect.NewResponse(&iamv1.RevokeMFADeviceResponse{}), nil
}

func (a *accountAPI) ListOrgMembers(_ context.Context, r *connect.Request[iamv1.ListOrgMembersRequest]) (*connect.Response[iamv1.ListOrgMembersResponse], error) {
	if r.Msg.GetPageToken() == "" {
		return connect.NewResponse(&iamv1.ListOrgMembersResponse{OrgMembers: []*iamv1.OrgMember{{Principal: "users/a", Role: "admin", Email: "a@example.com"}}, NextPageToken: "2"}), nil
	}
	return connect.NewResponse(&iamv1.ListOrgMembersResponse{OrgMembers: []*iamv1.OrgMember{{Principal: "users/bob", Role: "editor", Email: "bob@example.com"}}}), nil
}

func (a *accountAPI) InviteOrgMember(context.Context, *connect.Request[iamv1.InviteOrgMemberRequest]) (*connect.Response[iamv1.InviteOrgMemberResponse], error) {
	return connect.NewResponse(&iamv1.InviteOrgMemberResponse{AcceptToken: "the-secret"}), nil
}

func (a *accountAPI) AcceptInvite(context.Context, *connect.Request[iamv1.AcceptInviteRequest]) (*connect.Response[iamv1.AcceptInviteResponse], error) {
	return connect.NewResponse(&iamv1.AcceptInviteResponse{Principal: "users/a", Secret: "the-secret", NeedsCredentials: true}), nil
}

func (a *accountAPI) UpdateOrgMemberRole(_ context.Context, r *connect.Request[iamv1.UpdateOrgMemberRoleRequest]) (*connect.Response[iamv1.UpdateOrgMemberRoleResponse], error) {
	return connect.NewResponse(&iamv1.UpdateOrgMemberRoleResponse{Member: &iamv1.OrgMember{Principal: r.Msg.GetPrincipal(), Role: r.Msg.GetRole()}}), nil
}

func (a *accountAPI) RemoveOrgMember(context.Context, *connect.Request[iamv1.RemoveOrgMemberRequest]) (*connect.Response[iamv1.RemoveOrgMemberResponse], error) {
	return connect.NewResponse(&iamv1.RemoveOrgMemberResponse{}), nil
}

func (a *accountAPI) RevokeInvite(context.Context, *connect.Request[iamv1.RevokeInviteRequest]) (*connect.Response[iamv1.RevokeInviteResponse], error) {
	return connect.NewResponse(&iamv1.RevokeInviteResponse{}), nil
}

func (a *accountAPI) ListPendingInvites(context.Context, *connect.Request[iamv1.ListPendingInvitesRequest]) (*connect.Response[iamv1.ListPendingInvitesResponse], error) {
	return connect.NewResponse(&iamv1.ListPendingInvitesResponse{Invites: []*iamv1.PendingInvite{{Id: "invite-1", Email: "bob@example.com"}}}), nil
}

func (a *accountAPI) RequestEmailChange(context.Context, *connect.Request[iamv1.RequestEmailChangeRequest]) (*connect.Response[iamv1.RequestEmailChangeResponse], error) {
	return connect.NewResponse(&iamv1.RequestEmailChangeResponse{}), nil
}

func (a *accountAPI) ChangePassword(context.Context, *connect.Request[iamv1.ChangePasswordRequest]) (*connect.Response[iamv1.ChangePasswordResponse], error) {
	return connect.NewResponse(&iamv1.ChangePasswordResponse{}), nil
}

func (a *accountAPI) ResetPassword(context.Context, *connect.Request[iamv1.ResetPasswordRequest]) (*connect.Response[iamv1.ResetPasswordResponse], error) {
	return connect.NewResponse(&iamv1.ResetPasswordResponse{}), nil
}

func (a *accountAPI) ListNotifications(context.Context, *connect.Request[iamv1.ListNotificationsRequest]) (*connect.Response[iamv1.ListNotificationsResponse], error) {
	return connect.NewResponse(&iamv1.ListNotificationsResponse{}), nil
}

func (a *accountAPI) MarkNotificationsRead(context.Context, *connect.Request[iamv1.MarkNotificationsReadRequest]) (*connect.Response[iamv1.MarkNotificationsReadResponse], error) {
	return connect.NewResponse(&iamv1.MarkNotificationsReadResponse{MarkedCount: 1}), nil
}

func (a *accountAPI) GetSubscription(_ context.Context, r *connect.Request[webhooksv1.GetSubscriptionRequest]) (*connect.Response[webhooksv1.GetSubscriptionResponse], error) {
	if r.Msg.GetName() != "webhook-subscriptions/builds" {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("webhook not found"))
	}
	return connect.NewResponse(&webhooksv1.GetSubscriptionResponse{Subscription: &webhooksv1.Subscription{Name: r.Msg.GetName(), EndpointUrl: "https://hooks.example.com/x"}}), nil
}

func (a *accountAPI) CreateSubscription(context.Context, *connect.Request[webhooksv1.CreateSubscriptionRequest]) (*connect.Response[webhooksv1.CreateSubscriptionResponse], error) {
	return connect.NewResponse(&webhooksv1.CreateSubscriptionResponse{Subscription: &webhooksv1.Subscription{Name: "webhook-subscriptions/new"}, Secret: "the-secret"}), nil
}

func (a *accountAPI) UpdateSubscription(_ context.Context, r *connect.Request[webhooksv1.UpdateSubscriptionRequest]) (*connect.Response[webhooksv1.UpdateSubscriptionResponse], error) {
	return connect.NewResponse(&webhooksv1.UpdateSubscriptionResponse{Subscription: &webhooksv1.Subscription{Name: r.Msg.GetName()}}), nil
}

func (a *accountAPI) DeleteSubscription(context.Context, *connect.Request[webhooksv1.DeleteSubscriptionRequest]) (*connect.Response[webhooksv1.DeleteSubscriptionResponse], error) {
	return connect.NewResponse(&webhooksv1.DeleteSubscriptionResponse{}), nil
}

func (a *accountAPI) ReplyTicket(context.Context, *connect.Request[supportv1.ReplyTicketRequest]) (*connect.Response[supportv1.ReplyTicketResponse], error) {
	return connect.NewResponse(&supportv1.ReplyTicketResponse{}), nil
}

// serve answers every https address with the fake, whatever its host, and returns the path of a
// config file with the given profiles.
func (a *accountAPI) serve(t *testing.T, current string, profiles map[string]*config.Profile) string {
	t.Helper()
	stubBrowser(t, nil)
	t.Setenv("METALHOST_ORGANIZATION", "")
	t.Setenv("METALHOST_REGION", "")
	record := connect.WithInterceptors(connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, r connect.AnyRequest) (connect.AnyResponse, error) {
			a.requests = append(a.requests, r.Any())
			return next(ctx, r)
		}
	}))
	mux := http.NewServeMux()
	mux.Handle(iamv1connect.NewIamServiceHandler(a, record))
	mux.Handle(catalogv1connect.NewCatalogServiceHandler(a, record))
	mux.Handle(projectv1connect.NewProjectServiceHandler(a, record))
	mux.Handle(webhooksv1connect.NewWebhooksServiceHandler(a, record))
	mux.Handle(supportv1connect.NewSupportServiceHandler(a, record))
	server := httptest.NewTLSServer(restHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.hosts = append(a.hosts, r.Host)
		mux.ServeHTTP(w, r)
	})))
	t.Cleanup(server.Close)
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	saved := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = saved })

	path := filepath.Join(t.TempDir(), "saved.yaml")
	if profiles != nil {
		if err := config.Save(path, &config.File{CurrentProfile: current, Profiles: profiles}); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// signedIn serves the fake and returns the config file of somebody who is signed in to it.
func (a *accountAPI) signedIn(t *testing.T) string {
	t.Helper()
	return a.serve(t, "default", map[string]*config.Profile{"default": {
		Endpoint: accountEndpoint, APIKey: accountKey, Organization: "organizations/acme", Project: "organizations/acme/projects/main",
	}})
}

func savedProfile(t *testing.T, path, name string) config.Profile {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profiles[name] == nil {
		t.Fatalf("no profile %q", name)
	}
	return *cfg.Profiles[name]
}

// atTerminal lets a person answer the questions, with what the command reads from stdin.
func atTerminal(t *testing.T) {
	t.Helper()
	saved := stdinIsTerminal
	stdinIsTerminal = func(*cobra.Command) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = saved })
}

func requireChanges(t *testing.T, api *accountAPI, want ...string) {
	t.Helper()
	if got := api.changes(); !slices.Equal(got, want) {
		t.Fatalf("changed %v, want %v", got, want)
	}
}
