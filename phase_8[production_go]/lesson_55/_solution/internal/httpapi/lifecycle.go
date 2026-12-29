package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"example.com/shop/internal/logging"
)

// Config holds the settings of the web server.
type Config struct {
	Addr           string
	Origin         string        // the web page that may call this API
	RequestTimeout time.Duration // how long one request may work
	DrainDelay     time.Duration // between "not ready" and closing the port
	Grace          time.Duration // how long running work may take to finish
}

func newHTTPServer(cfg Config, h http.Handler, logger *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              cfg.Addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,                    // stops clients that send headers slowly
		ReadTimeout:       10 * time.Second,                   // headers and body together
		WriteTimeout:      cfg.RequestTimeout + 5*time.Second, // must be longer than the work
		IdleTimeout:       60 * time.Second,                   // unused keep-alive connections
		MaxHeaderBytes:    16 << 10,                           // 16 KiB
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// withTimeout puts a deadline on the context of every request.
func withTimeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// Background runs work that must outlive a request but not the program.
type Background struct {
	logger *slog.Logger
	wg     sync.WaitGroup
}

// Go starts a job. It keeps the log attributes of ctx, such as the request ID,
// but it goes on when ctx ends.
func (b *Background) Go(ctx context.Context, name string, limit time.Duration, fn func(context.Context) error) {
	ctx = logging.NewScope(context.WithoutCancel(ctx))
	logging.Add(ctx, slog.String("job", name))
	b.wg.Go(func() {
		defer func() { // a panic here would kill the whole server
			if v := recover(); v != nil {
				b.logger.ErrorContext(ctx, "background panic", "value", v, "stack", string(debug.Stack()))
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		if err := fn(ctx); err != nil {
			b.logger.ErrorContext(ctx, "background job failed", "error", err)
			return
		}
		b.logger.InfoContext(ctx, "background job done")
	})
}

// Wait waits for all jobs, but not longer than ctx allows.
func (b *Background) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// serve runs the server until ctx ends, then shuts down in the right order.
func serve(ctx context.Context, cfg Config, server *http.Server, ready *atomic.Bool, bg *Background, logger *slog.Logger) error {
	// Open the port first, so that "port in use" is reported at once.
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(ln) }()
	ready.Store(true)
	logger.InfoContext(ctx, "listening", "url", "http://"+ln.Addr().String())

	select {
	case err := <-failed: // it stopped although nobody asked for it
		return err
	case <-ctx.Done():
	}

	// 1. Tell the load balancer to send new requests somewhere else.
	logger.InfoContext(ctx, "shutting down", "grace", cfg.Grace.String())
	ready.Store(false)
	time.Sleep(cfg.DrainDelay)

	// ctx is already cancelled, so the grace period needs a new one.
	grace, cancel := context.WithTimeout(context.Background(), cfg.Grace)
	defer cancel()

	// 2. Close the port and wait for the running requests.
	if err := server.Shutdown(grace); err != nil {
		return errors.Join(fmt.Errorf("requests still running: %w", err), server.Close())
	}
	// 3. Then wait for the work those requests started.
	if err := bg.Wait(grace); err != nil {
		return fmt.Errorf("background jobs still running: %w", err)
	}
	logger.InfoContext(ctx, "stopped cleanly")
	return nil
}
