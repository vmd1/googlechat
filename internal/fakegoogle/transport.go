package fakegoogle

import (
	"net/http"
	"net/http/httptest"
)

// Transport starts a TLS test server and returns a transport which sends every
// request to it, whatever the host, and a function to stop it.
func (s *Server) Transport() (http.RoundTripper, func()) {
	server := httptest.NewTLSServer(s)
	base := server.Client().Transport
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.Host = req.URL.Host
			clone.URL.Host = server.Listener.Addr().String()
			resp, err := base.RoundTrip(clone)
			if resp != nil {
				resp.Request = req
			}
			return resp, err
		}), func() {
			server.CloseClientConnections()
			server.Close()
		}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
