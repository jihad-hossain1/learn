package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/logging"
)

type userKey struct{}

// currentUser returns the logged-in user. It's only set behind loggedIn or admin.
func currentUser(ctx context.Context) (auth.User, bool) {
	u, ok := ctx.Value(userKey{}).(auth.User)
	return u, ok
}

func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

// loggedIn runs next only for a valid session, with the user in the context.
func (s *Server) loggedIn(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		token, ok := bearerToken(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			return newError(http.StatusUnauthorized, "login_required", "please log in")
		}
		u, err := s.auth.UserByToken(r.Context(), token)
		if err != nil && !errors.Is(err, auth.ErrNoSession) {
			return err // our problem: a 500, not a 401
		}
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			return newError(http.StatusUnauthorized, "invalid_token", "please log in again")
		}
		logging.Add(r.Context(), slog.String("user", u.ID))
		return next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	}
}

// admin runs next only for administrators.
func (s *Server) admin(next handler) handler {
	return s.loggedIn(func(w http.ResponseWriter, r *http.Request) error {
		if u, ok := currentUser(r.Context()); !ok || u.Role != auth.RoleAdmin {
			return newError(http.StatusForbidden, "forbidden", "only administrators may do this")
		}
		return next(w, r)
	})
}

type CredentialsRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// LogValue is what slog prints instead of the struct.
func (c CredentialsRequest) LogValue() slog.Value { return slog.StringValue("[credentials]") }

type UserResponse struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

type LoginResponse struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[CredentialsRequest](w, r)
	if err != nil {
		return err
	}
	u, err := s.auth.Register(r.Context(), req.Email, req.Password, auth.RoleUser)
	if err != nil {
		return err
	}
	s.bg.Go(r.Context(), "welcome email", 10*time.Second, func(ctx context.Context) error {
		return sendWelcomeEmail(ctx, u.Email)
	})
	return writeJSON(w, http.StatusCreated, UserResponse{u.ID, u.Email, u.Role})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[CredentialsRequest](w, r)
	if err != nil {
		return err
	}
	token, expires, err := s.auth.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store") // never keep a token in a cache
	return writeJSON(w, http.StatusOK, LoginResponse{token, expires.UTC()})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) error {
	if token, ok := bearerToken(r); ok {
		if err := s.auth.Logout(r.Context(), token); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) error {
	u, ok := currentUser(r.Context())
	if !ok {
		return newError(http.StatusUnauthorized, "login_required", "please log in")
	}
	return writeJSON(w, http.StatusOK, UserResponse{u.ID, u.Email, u.Role})
}
