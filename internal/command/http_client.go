package command

import (
	"net/http"

	"github.com/AES-Services/metalhost-cli/internal/httpclient"
)

// checkEndpoint refuses an endpoint the API key must not be sent to.
func checkEndpoint(endpoint string) error {
	if err := httpclient.CheckEndpoint(endpoint); err != nil {
		return refuse("%v", err)
	}
	return nil
}

// apiHTTPClient is the HTTP client for every request to the API. Without a key it sends none, as
// for a login.
func apiHTTPClient(apiKey, userAgent string) *http.Client {
	return httpclient.New(apiKey, userAgent)
}
