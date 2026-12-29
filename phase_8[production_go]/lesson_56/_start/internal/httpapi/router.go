package httpapi

import "net/http"

// jsonErrors turns the router's own plain-text 404 and 405 into our format.
func jsonErrors(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, pattern := mux.Handler(r)
		if pattern != "" { // a route matches: carry on as normal
			mux.ServeHTTP(w, r)
			return
		}
		// No route matches. Ask the router's error handler what it would say.
		probe := &probeWriter{header: http.Header{}}
		h.ServeHTTP(probe, r)
		if probe.status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", probe.header.Get("Allow"))
			writeError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed",
				r.Method+" is not allowed here"))
			return
		}
		writeError(w, r, newError(http.StatusNotFound, "no_such_route", "no such URL"))
	})
}

// probeWriter is a ResponseWriter that only remembers the status and headers.
type probeWriter struct {
	header http.Header
	status int
}

func (p *probeWriter) Header() http.Header         { return p.header }
func (p *probeWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *probeWriter) WriteHeader(status int)      { p.status = status }
