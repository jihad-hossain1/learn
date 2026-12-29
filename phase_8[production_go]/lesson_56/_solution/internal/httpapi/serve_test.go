package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestGracefulShutdown needs a real server: it's about connections.
func TestGracefulShutdown(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		_, _ = io.WriteString(w, "order saved")
	})
	logger := slog.New(slog.DiscardHandler)
	cfg := Config{Addr: "localhost:0", RequestTimeout: 10 * time.Second, Grace: 10 * time.Second}
	server := newHTTPServer(cfg, h, logger)
	addr := make(chan string, 1)
	server.BaseContext = func(ln net.Listener) context.Context { // tells us the real port
		addr <- ln.Addr().String()
		return context.Background()
	}

	var ready atomic.Bool
	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- serve(ctx, cfg, server, &ready, &Background{logger: logger}, logger) }()
	url := "http://" + <-addr

	// 1. A customer's request is running ...
	type answer struct {
		body string
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			answers <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		answers <- answer{string(body), err}
	}()
	<-started

	// 2. ... when the server is told to stop.
	stop()
	select {
	case err := <-stopped:
		t.Fatalf("serve didn't wait for the running request: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if ready.Load() {
		t.Error("the server still says that it's ready")
	}

	// 3. The request may finish, and only then does the server end.
	close(finish)
	if a := <-answers; a.err != nil || a.body != "order saved" {
		t.Errorf("the customer got %q, %v", a.body, a.err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("serve() = %v, want nil", err)
	}
}
