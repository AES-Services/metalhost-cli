// Package httpclient is how the CLI reaches the API: which endpoints it accepts, and the HTTP client
// that carries the API key. It knows nothing of the API's messages, so every package can use it.
package httpclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/AES-Services/metalhost-sdk/metalhost"
)

// timeout is how long a request may take. A card charge, an order and a disk that is attached can
// take up to 90 seconds; who stops waiting earlier does not learn whether they were done.
const timeout = 100 * time.Second

// CheckEndpoint refuses an endpoint the API key must not be sent to: one without encryption, unless
// it is on this machine, and anything that is no address at all.
func CheckEndpoint(endpoint string) error {
	endpoint = strings.TrimSpace(endpoint)
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("%q is not an API endpoint; want https://api.metalhost.net", endpoint)
	}
	if u.User != nil {
		return fmt.Errorf("the endpoint %s must not have a user name or password in it", u.Redacted())
	}
	if !private(u) {
		return fmt.Errorf("%s is not encrypted: others on the network could read your API key. Use https://; http:// is only for localhost", endpoint)
	}
	return nil
}

// private reports whether nobody on the network can read what is sent to u.
func private(u *url.URL) bool {
	if u.Scheme == "https" || u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// New is an HTTP client that signs every request with the API key, if there is one. It sends nothing
// over an unencrypted connection to another machine, and never follows a redirect: the key would go
// along to wherever it leads.
func New(apiKey, userAgent string) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     guard{metalhost.Config{APIKey: apiKey, UserAgent: userAgent}.RoundTripper(http.DefaultTransport)},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// guard refuses what must not go on, and says why. It does so with a code that means a refusal, so
// that a command knows that nothing was changed.
type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(req *http.Request) (*http.Response, error) {
	endpoint := req.URL.Scheme + "://" + req.URL.Host
	if !private(req.URL) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, CheckEndpoint(endpoint))
	}
	resp, err := g.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		target := "another address"
		if to, err := resp.Location(); err == nil && to.Host != "" {
			target = to.Scheme + "://" + to.Host
		}
		return answer(resp, connect.CodeFailedPrecondition, fmt.Sprintf(
			"%s sent this request on to %s. The CLI does not follow, because your credentials would go there too. Check the endpoint", endpoint, target))
	}
	return resp, nil
}

// answer is resp with an error of the API's form as its body, which every command can read. The
// status stays.
func answer(resp *http.Response, code connect.Code, message string) (*http.Response, error) {
	body, err := json.Marshal(map[string]string{"code": code.String(), "message": message})
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	resp.ContentLength, resp.TransferEncoding, resp.Uncompressed = int64(len(body)), nil, false
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}
