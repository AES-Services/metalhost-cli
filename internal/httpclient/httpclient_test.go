package httpclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
)

func TestCheckEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"https://api.metalhost.net", " https://api.metalhost.net/ ", "https://10.0.0.1:8443",
		"http://localhost:8080", "http://127.0.0.1:8080", "http://127.1.2.3", "http://[::1]:8080",
	} {
		if err := CheckEndpoint(endpoint); err != nil {
			t.Errorf("CheckEndpoint(%q) = %v", endpoint, err)
		}
	}
	for endpoint, want := range map[string]string{
		"":                             "is not an API endpoint",
		"api.metalhost.net":            "is not an API endpoint",
		"api.metalhost.net:443":        "is not an API endpoint",
		"ftp://api.metalhost.net":      "is not an API endpoint",
		"https://":                     "is not an API endpoint",
		"http://api.metalhost.net":     "http://api.metalhost.net is not encrypted",
		"http://10.0.0.1:8080":         "http://10.0.0.1:8080 is not encrypted",
		"http://localhost.example.com": "is not encrypted",
	} {
		if err := CheckEndpoint(endpoint); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckEndpoint(%q) = %v, want %q", endpoint, err, want)
		}
	}
	err := CheckEndpoint("https://me:hunter2@api.metalhost.net")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("an endpoint with a password: %v", err)
	}
}

func TestClientWaitsAsLongAsACharge(t *testing.T) {
	if got := New("key", "test").Timeout; got != 100*time.Second {
		t.Fatalf("timeout = %s", got)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		var key string
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key = r.Header.Get("Authorization")
			http.Redirect(w, r, other.URL+"/login?next=x", status)
		}))
		resp, err := New("the-key", "test").Post(api.URL+"/x", "application/json", strings.NewReader("{}"))
		api.Close()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if key != "Bearer the-key" {
			t.Fatalf("%d: the API got the key %q", status, key)
		}
		if resp.StatusCode != status || !strings.Contains(string(body), `{"code":"failed_precondition","message":"`+api.URL+" sent this request on to "+other.URL+".") {
			t.Errorf("%d: answer %d %s", status, resp.StatusCode, body)
		}
	}
	if len(elsewhere) != 0 {
		t.Fatalf("%d requests followed a redirect, with the keys %q", len(elsewhere), elsewhere)
	}
}

func TestClientSendsNothingUnencryptedToAnotherMachine(t *testing.T) {
	requests := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer proxy.Close()
	saved := http.DefaultTransport
	defer func() { http.DefaultTransport = saved }()
	http.DefaultTransport = &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) }}
	_, err := New("the-key", "test").Get("http://api.example.test/x")
	if requests != 0 || err == nil || !strings.Contains(err.Error(), "http://api.example.test is not encrypted") {
		t.Fatalf("%d requests, error %v", requests, err)
	}
}

// The generated clients name a method, and the API gets the REST request of that method.
func TestClientCallsTheRESTAPI(t *testing.T) {
	var seen []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		_, _ = io.WriteString(w, "{}")
	}))
	defer api.Close()
	get := func(body string) error {
		resp, err := New("the-key", "test").Post(api.URL+"/metalhost.compute.v1.ComputeService/GetVirtualMachine", "application/json", strings.NewReader(body))
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := get(`{"name":"virtual-machines/1"}`); err != nil || len(seen) != 1 || seen[0] != "GET /v1/vms/1" {
		t.Fatalf("requests %q, error %v", seen, err)
	}
	// What has no path is a mistake in the request, and not an API that does not answer.
	for body, want := range map[string]string{`{}`: "name is empty", `{"name":"disks/1"}`: `"disks/1" is no name of the form virtual-machines/{}`} {
		err := get(body)
		if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "ComputeService/GetVirtualMachine: name") {
			t.Errorf("%s: %v", body, err)
		}
	}
	api.Close()
	if err := get(`{"name":"virtual-machines/1"}`); err == nil || connect.CodeOf(err) == connect.CodeInvalidArgument {
		t.Errorf("no API: %v", err)
	}
	if len(seen) != 1 {
		t.Errorf("requests %q", seen)
	}
}
