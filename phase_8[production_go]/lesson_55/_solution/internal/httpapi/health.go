package httpapi

import (
	"context"
	"net/http"
	"time"
)

// GET /health: is the process alive? If not, restart it.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// GET /ready: should it get new requests right now?
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) error {
	if !s.ready.Load() {
		return newError(http.StatusServiceUnavailable, "not_ready", "shutting down")
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := s.ping(ctx); err != nil {
		return newError(http.StatusServiceUnavailable, "not_ready", "no database")
	}
	return writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// pause is a sleep that stops when ctx ends (Lesson 31).
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sendWelcomeEmail pretends to talk to a slow mail server.
func sendWelcomeEmail(ctx context.Context, to string) error {
	return pause(ctx, 2*time.Second)
}
