package command

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/AES-Services/metalhost-cli/internal/config"
)

func callDynamic(ctx context.Context, t *testing.T, endpoint string) error {
	t.Helper()
	md, err := findMethod("StorageService", "GetDisk")
	if err != nil {
		t.Fatal(err)
	}
	cc := &commandContext{root: &rootOptions{}, profile: &config.Profile{Endpoint: endpoint}}
	_, err = cc.dynamicCall(ctx, md, dynamicpb.NewMessage(md.Input()))
	if err == nil {
		t.Fatal("the call did not fail")
	}
	return err
}

// The generated clients give the same codes.
func TestDynamicCallCodeOfAnAnswerThatIsNotFromTheAPI(t *testing.T) {
	for status, want := range map[int]connect.Code{
		401: connect.CodeUnauthenticated, 403: connect.CodePermissionDenied, 404: connect.CodeUnimplemented, 429: connect.CodeUnavailable,
		500: connect.CodeUnknown, 502: connect.CodeUnavailable, 503: connect.CodeUnavailable, 504: connect.CodeUnavailable,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "<html>gateway page</html>", status)
		}))
		err := callDynamic(t.Context(), t, server.URL)
		server.Close()
		if connect.CodeOf(err) != want || !strings.Contains(err.Error(), http.StatusText(status)) || strings.Contains(err.Error(), "<html>") {
			t.Errorf("%d: %v (%v), want %v", status, err, connect.CodeOf(err), want)
		}
	}
}

func TestDynamicCallWithoutAnAnswer(t *testing.T) {
	server := httptest.NewServer(nil)
	server.Close()
	if err := callDynamic(t.Context(), t, server.URL); connect.CodeOf(err) != connect.CodeUnavailable || strings.Contains(err.Error(), "Post ") {
		t.Errorf("refused connection: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := callDynamic(ctx, t, server.URL); connect.CodeOf(err) != connect.CodeCanceled || !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted: %v", err)
	}
}

func TestNoCommandCallsTheAPIUnchecked(t *testing.T) {
	if got := runCLI(t, "", "x-dyn", "StorageService", "DeleteDisk"); got.code == 0 || !strings.Contains(got.stderr, "unknown command") {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
}
