package runtime

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AES-Services/metalhost-cli/internal/config"
)

func TestSDKConfigRefusesAnUnencryptedEndpoint(t *testing.T) {
	r := &Runtime{Profile: &config.Profile{Endpoint: "http://api.example.test", APIKey: "secret"}}
	if _, err := r.SDKConfig(); err == nil || !strings.Contains(err.Error(), "http://api.example.test is not encrypted") {
		t.Fatalf("error = %v", err)
	}
}

func TestSDKConfigClientHasATimeoutAndFollowsNoRedirect(t *testing.T) {
	r := &Runtime{Profile: &config.Profile{Endpoint: "https://api.example.test", APIKey: "secret"}}
	cfg, err := r.SDKConfig()
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Client()
	if c.Timeout != 100*time.Second || c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatalf("client = %+v", c)
	}
}
