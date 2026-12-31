package command

import (
	"net/http"
	"net/http/httptest"

	"github.com/AES-Services/metalhost-sdk/metalhost"
	"github.com/AES-Services/metalhost-sdk/metalhost/restclient/resttest"
)

// restHandler puts an API that answers by RPC at the REST paths, where the real one is. Each request
// that it gets has a JSON body.
func restHandler(api http.Handler) http.Handler {
	return resttest.Handler(metalhost.RESTPaths(), api)
}

func restServer(api http.Handler) *httptest.Server { return httptest.NewServer(restHandler(api)) }
