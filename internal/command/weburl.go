package command

import (
	"net/url"
	"strings"
)

// webApp is the address of the web app that belongs to an API endpoint, for the steps that only the
// app can do: signing up and accepting a quote.
func webApp(endpoint string) (string, error) {
	const production = "https://app.metalhost.com"
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return production, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", refuse("%q is not an API endpoint; want https://api.metalhost.net", endpoint)
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "api.metalhost.net", "api.metalhost.com":
		return production, nil
	}
	// Another installation serves its app beside its API, on the same scheme and port.
	if rest, ok := strings.CutPrefix(host, "api."); ok {
		app := "app." + rest
		if port := u.Port(); port != "" {
			app += ":" + port
		}
		return u.Scheme + "://" + app, nil
	}
	return "", refuse("the web app that belongs to %s is not known; open its sign-up page in a browser", endpoint)
}
