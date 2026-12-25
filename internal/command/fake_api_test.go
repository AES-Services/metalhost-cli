package command

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	noAnswer = "no answer" // the connection ends before the answer
	refusal  = "refused: " // the answer is an error: its code and message follow
)

// fakeAPI answers each method with JSON messages, one after the other; the last one is repeated. A
// method it has no answer for does not exist.
type fakeAPI struct {
	mu      sync.Mutex
	answers map[string][]string
	calls   []fakeCall
	stdin   string
	url     string
}

type fakeCall struct{ method, key, body string }

func newFakeAPI(t *testing.T, answers map[string][]string) *fakeAPI {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_ORGANIZATION", "METALHOST_PROJECT", "METALHOST_REGION", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	api := &fakeAPI{answers: answers}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service, name := path.Split(strings.TrimPrefix(r.URL.Path, "/"))
		method, err := findMethod(strings.TrimSuffix(service, "/"), name)
		if err != nil {
			t.Error(err)
			return
		}
		wire, _ := io.ReadAll(r.Body)
		request := dynamicpb.NewMessage(method.Input())
		asJSON := strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
		if asJSON {
			err = protojson.Unmarshal(wire, request)
		} else {
			err = proto.Unmarshal(wire, request)
		}
		if err != nil {
			t.Error(err)
		}
		body, _ := protojson.Marshal(request)
		api.mu.Lock()
		defer api.mu.Unlock()
		api.calls = append(api.calls, fakeCall{name, r.Header.Get("Idempotency-Key"), strings.ReplaceAll(string(body), `": `, `":`)})

		answer := refusal + "unimplemented no such method"
		if left := api.answers[name]; len(left) > 0 {
			answer = left[0]
			if len(left) > 1 {
				api.answers[name] = left[1:]
			}
		}
		if answer == noAnswer {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		if text, refused := strings.CutPrefix(answer, refusal); refused {
			code, message, _ := strings.Cut(text, " ")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"`+code+`","message":"`+message+`"}`)
			return
		}
		response := dynamicpb.NewMessage(method.Output())
		if err := protojson.Unmarshal([]byte(answer), response); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if asJSON {
			w.Header().Set("Content-Type", "application/json")
			raw, _ := protojson.Marshal(response)
			_, _ = w.Write(raw)
			return
		}
		raw, _ := proto.Marshal(response)
		w.Header().Set("Content-Type", "application/proto")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(server.Close)
	api.url = server.URL
	return api
}

func (a *fakeAPI) run(t *testing.T, args ...string) cliResult {
	t.Helper()
	return runCLI(t, a.stdin, append([]string{"--endpoint", a.url, "--project", "projects/p", "--region", "datacenters/d"}, args...)...)
}

// answer changes the answer of one method.
func (a *fakeAPI) answer(method, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers[method] = []string{text}
}

// sent are the requests of one method.
func (a *fakeAPI) sent(method string) []fakeCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	var calls []fakeCall
	for _, c := range a.calls {
		if c.method == method {
			calls = append(calls, c)
		}
	}
	return calls
}

// only is the one request of a method, and fails the test when there is none or more than one.
func (a *fakeAPI) only(t *testing.T, method string) fakeCall {
	t.Helper()
	calls := a.sent(method)
	if len(calls) != 1 {
		t.Fatalf("%d requests of %s, want 1: %+v", len(calls), method, a.calls)
	}
	return calls[0]
}

// asTerminal makes a command believe that a person is, or is not, at the terminal.
func asTerminal(t *testing.T, terminal bool) {
	t.Helper()
	saved := stdinIsTerminal
	stdinIsTerminal = func(*cobra.Command) bool { return terminal }
	t.Cleanup(func() { stdinIsTerminal = saved })
}
