package command

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AES-Services/metalhost-cli/internal/config"
)

func TestARedirectIsAnErrorThatNamesTheEndpoint(t *testing.T) {
	followed := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed++ }))
	defer other.Close()
	for _, status := range []int{302, 307} {
		moved := httptest.NewServer(http.RedirectHandler(other.URL, status))
		got, _, _ := keyLogin(t, "ann-1", func(string) *config.File {
			return &config.File{CurrentProfile: "dev", Profiles: map[string]*config.Profile{"dev": {Endpoint: moved.URL}}}
		})
		moved.Close()
		requireCode(t, got, exitInvalid)
		requireText(t, "stderr", got.stderr, moved.URL+" sent this request on to "+other.URL)
		if strings.Contains(got.stderr, "Post ") {
			t.Errorf("stderr names the call:\n%s", got.stderr)
		}
	}
	if followed != 0 {
		t.Fatalf("%d redirects were followed", followed)
	}
}
