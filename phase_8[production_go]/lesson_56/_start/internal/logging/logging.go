// Package logging builds our logger, and collects what belongs to a request.
package logging

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
)

// New returns a logger that writes "json" (for machines) or text (for people).
// It adds everything that Add has put into the context.
func New(w io.Writer, format string, level slog.Leveler) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: redact}
	if format == "json" {
		return slog.New(contextHandler{slog.NewJSONHandler(w, opts)})
	}
	return slog.New(contextHandler{slog.NewTextHandler(w, opts)})
}

// redact is only a safety net: it sees the names of attributes, but not the
// fields inside a struct.
func redact(_ []string, a slog.Attr) slog.Attr {
	switch strings.ToLower(a.Key) {
	case "password", "token", "authorization", "cookie":
		return slog.String(a.Key, "[redacted]")
	}
	return a
}

// --- attributes in the context ---

type scopeKey struct{}

// scope is a pointer in the context. So a handler deep inside can add
// something that a middleware further outside will see.
type scope struct {
	mu    sync.Mutex
	attrs []slog.Attr
}

func scopeOf(ctx context.Context) *scope {
	s, _ := ctx.Value(scopeKey{}).(*scope)
	return s
}

func (s *scope) all() []slog.Attr {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.attrs)
}

// NewScope returns a context for one piece of work, such as a request or a
// job. It starts with the attributes that ctx already has.
func NewScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{attrs: scopeOf(ctx).all()})
}

// Add adds attributes to all later lines of this scope. Without a scope,
// it does nothing.
func Add(ctx context.Context, attrs ...slog.Attr) {
	if s := scopeOf(ctx); s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.attrs = append(s.attrs, attrs...)
	}
}

// contextHandler adds the attributes of the scope to every line.
type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if attrs := scopeOf(ctx).all(); len(attrs) > 0 {
		r = r.Clone() // slog asks for this before changing a record
		r.AddAttrs(attrs...)
	}
	return h.Handler.Handle(ctx, r)
}

// Without these two, logger.With(...) would return a handler that has
// forgotten the context.

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}
