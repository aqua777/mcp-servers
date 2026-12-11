package k8s

import (
	"fmt"
	"net/http"
)

// guardTransport rejects every non-GET request.
type guardTransport struct {
	base http.RoundTripper
}

// readOnlyTransport wraps base and rejects every request whose method is not
// GET with an error, without calling base. It is installed through
// rest.Config.Wrap on every rest.Config the server builds.
//
// Args:    base: the underlying transport (nil means http.DefaultTransport).
// Returns: a RoundTripper.
// Errors:  (from RoundTrip) a non-nil error for methods other than GET; the
//
//	error text names the method and URL path.
func readOnlyTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &guardTransport{base: base}
}

// RoundTrip forwards GET requests and rejects everything else.
func (g *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("k8s-mcp is read-only: %s %s rejected", req.Method, req.URL.Path)
	}
	return g.base.RoundTrip(req)
}
