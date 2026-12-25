package command

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func isolatedMonitoringCLI(t *testing.T) []string {
	t.Helper()
	for _, key := range []string{"METALHOST_PROFILE", "METALHOST_API_KEY", "METALHOST_ENDPOINT", "METALHOST_PROJECT", "METALHOST_FORMAT"} {
		t.Setenv(key, "")
	}
	return []string{"--config", filepath.Join(t.TempDir(), "missing.yaml"), "--project", "projects/fixture", "--format", "json"}
}

func TestMonitoringConfigurationNeverIncludesCredential(t *testing.T) {
	args := isolatedMonitoringCLI(t)
	t.Setenv("METALHOST_API_KEY", "mha_do-not-include-in-config")
	for _, target := range []string{"grafana", "prometheus"} {
		c := NewRootCommand()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetErr(&out)
		c.SetArgs(append(args, "--endpoint", "https://api.example.invalid", "monitoring", "config", "--target", target))
		if err := c.Execute(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "mha_do-not-include-in-config") || !strings.Contains(out.String(), "https://api.example.invalid/v1/monitoring/projects/fixture/") {
			t.Fatal("config leaked key or lost scope")
		}
		if target == "prometheus" && (!strings.Contains(out.String(), "honor_timestamps: true") || strings.Count(out.String(), "credentials_file:") != 2) {
			t.Fatal("scrape/discovery auth or source timestamps missing")
		}
		if target == "grafana" && !strings.Contains(out.String(), "Bearer $METALHOST_METRICS_KEY") {
			t.Fatal("Grafana credential placeholder missing")
		}
	}
}

func TestHostedPromQLAuthenticatesAndRejectsRedirect(t *testing.T) {
	args := isolatedMonitoringCLI(t)
	t.Setenv("METALHOST_API_KEY", "mha_fixture-test-key")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer mha_fixture-test-key" || r.Header.Get("X-Scope-OrgID") != "" {
			t.Error("wrong credential or caller-controlled tenant")
		}
		if r.URL.Query().Get("query") != "sum(metalhost_vm_observed_running)" {
			t.Error("query changed")
		}
		if calls == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
			return
		}
		http.Redirect(w, r, "https://example.invalid/no-token", http.StatusFound)
	}))
	defer server.Close()
	for run := 0; run < 2; run++ {
		c := NewRootCommand()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetErr(&out)
		c.SetArgs(append(args, "--endpoint", server.URL, "monitoring", "promql", "sum(metalhost_vm_observed_running)"))
		err := c.Execute()
		if run == 0 && (err != nil || !strings.Contains(out.String(), "success")) {
			t.Fatalf("query: %s %v", out.String(), err)
		}
		if run == 1 && (err == nil || !strings.Contains(err.Error(), "302")) {
			t.Fatalf("redirect not rejected: %v", err)
		}
	}
	if calls != 2 {
		t.Fatalf("requests %d", calls)
	}
}

func TestHostedPromQLRejectsPartialRangeBeforeNetwork(t *testing.T) {
	args := isolatedMonitoringCLI(t)
	c := NewRootCommand()
	c.SetArgs(append(args, "--endpoint", "https://example.invalid", "monitoring", "promql", "up", "--start", "2026-09-20T00:00:00Z"))
	if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "range requires") {
		t.Fatalf("invalid range accepted: %v", err)
	}
}

func promQL(t *testing.T, status int, answer string, args ...string) cliResult {
	t.Helper()
	isolatedMonitoringCLI(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	return runCLI(t, "", append([]string{"--project", "projects/p", "--endpoint", server.URL, "monitoring", "promql", "up"}, args...)...)
}

func TestPromQLShowsEachSample(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       []string
	}{
		{"vector", `{"resultType":"vector","result":[{"metric":{"__name__":"up","vm":"web","dc":"d"},"value":[1700000000.5,"1"]}]}`, []string{`up{dc="d", vm="web"}`, "2023-11-14 22:13:20", "1"}},
		{"matrix", `{"resultType":"matrix","result":[{"metric":{},"values":[[1700000000,"1"],[1700000060,"2.5"]]}]}`, []string{"{}", "2023-11-14 22:13:20", "2023-11-14 22:14:20", "2.5"}},
		{"scalar", `{"resultType":"scalar","result":[1700000000,"7"]}`, []string{"2023-11-14 22:13:20", "7"}},
		{"empty", `{"resultType":"vector","result":[]}`, []string{"The query has no result."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := promQL(t, http.StatusOK, `{"status":"success","data":`+tc.data+`}`)
			if got.code != 0 || strings.Contains(got.stdout, "map[") {
				t.Fatalf("code %d:\n%s%s", got.code, got.stdout, got.stderr)
			}
			requireText(t, "stdout", got.stdout, tc.want...)
		})
	}
}

func TestPromQLSaysWhyAQueryFailed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		answer string
		code   int
		want   string
	}{
		{"mistyped", http.StatusBadRequest, `{"status":"error","error":"parse error: unclosed left parenthesis"}`, exitInvalid, "parse error: unclosed left parenthesis"},
		{"not signed in", http.StatusUnauthorized, "", exitUnauthacted, "not signed in"},
		{"not allowed", http.StatusForbidden, "", exitPermission, "may not read the metrics"},
		{"down", http.StatusBadGateway, "<html>", exitUnavailable, "not available now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := promQL(t, tc.status, tc.answer)
			if got.code != tc.code {
				t.Fatalf("code %d, want %d:\n%s", got.code, tc.code, got.stderr)
			}
			requireText(t, "stderr", got.stderr, tc.want)
		})
	}

	isolatedMonitoringCLI(t)
	got := runCLI(t, "", "--project", "projects/p", "--endpoint", "http://127.0.0.1:1", "monitoring", "promql", "up")
	if got.code != exitUnavailable {
		t.Fatalf("no connection: code %d:\n%s", got.code, got.stderr)
	}
	requireText(t, "stderr", got.stderr, "the query was not answered", "refused")
}
