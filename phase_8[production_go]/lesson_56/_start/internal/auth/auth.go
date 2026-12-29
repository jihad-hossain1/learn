// Package auth knows users, passwords and sessions, but neither HTTP nor SQL.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"example.com/shop/internal/shop"
)

const (
	RoleUser  = "user"
	RoleAdmin = "admin"

	bcryptCost      = 12
	sessionLifetime = 24 * time.Hour
)

var (
	ErrEmailTaken = errors.New("email already registered")
	ErrBadLogin   = errors.New("wrong email or password")
	ErrNoSession  = errors.New("no valid session")
	ErrNoUser     = errors.New("no such user")
)

// User has no JSON tags on purpose: it's never sent to a client.
type User struct {
	ID    string
	Email string
	Role  string
}

// LogValue keeps the email address out of the logs.
func (u User) LogValue() slog.Value {
	return slog.GroupValue(slog.String("id", u.ID), slog.String("role", u.Role))
}

// Store is what this package needs from a database. The comments name the
// errors that every Store must use.
type Store interface {
	CreateUser(ctx context.Context, u User, passwordHash []byte) error                      // ErrEmailTaken
	UserByEmail(ctx context.Context, email string) (u User, passwordHash []byte, err error) // ErrNoUser
	CreateSession(ctx context.Context, tokenHash []byte, userID string, expires time.Time) error
	UserBySession(ctx context.Context, tokenHash []byte, now time.Time) (User, error) // ErrNoSession
	DeleteSession(ctx context.Context, tokenHash []byte) error
	DeleteOldSessions(ctx context.Context, now time.Time) error
}

type Service struct {
	store     Store
	now       func() time.Time
	cost      int    // of bcrypt
	dummyHash []byte // compared when the email is unknown
}

func New(store Store, now func() time.Time) (*Service, error) {
	return newService(store, now, bcryptCost)
}

// newService lets our tests choose a cheaper cost.
func newService(store Store, now func() time.Time, cost int) (*Service, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), cost)
	if err != nil {
		return nil, err
	}
	return &Service{store: store, now: now, cost: cost, dummyHash: dummy}, nil
}

func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Register creates a user. The caller decides the role, never the client.
func (s *Service) Register(ctx context.Context, email, password, role string) (User, error) {
	email = normalizeEmail(email)
	bad := shop.Problems{}
	addr, err := mail.ParseAddress(email)
	bad.Check(err == nil && addr.Address == email, "email", "is not a valid email address")
	bad.Check(len(email) <= 254, "email", "is too long") // the longest that mail servers accept
	bad.Check(utf8.RuneCountInString(password) >= 10, "password", "must be at least 10 characters")
	bad.Check(len(password) <= 72, "password", "is too long") // bcrypt's limit, in bytes
	if err := bad.Err(); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}

	u := User{ID: rand.Text(), Email: email, Role: role}
	if err := s.store.CreateUser(ctx, u, hash); err != nil {
		return User{}, err
	}
	return u, nil
}

// Login returns a new session token. An unknown email and a wrong password
// give the same error, after the same amount of work.
func (s *Service) Login(ctx context.Context, email, password string) (token string, expires time.Time, err error) {
	u, hash, err := s.store.UserByEmail(ctx, normalizeEmail(email))
	known := err == nil
	if err != nil && !errors.Is(err, ErrNoUser) {
		return "", time.Time{}, err // the database has a problem, not the user
	}
	if !known {
		hash = s.dummyHash
	}
	err = bcrypt.CompareHashAndPassword(hash, []byte(password))
	if err != nil || !known {
		return "", time.Time{}, ErrBadLogin
	}

	if err := s.store.DeleteOldSessions(ctx, s.now()); err != nil {
		return "", time.Time{}, err
	}
	token = rand.Text()
	expires = s.now().Add(sessionLifetime)
	err = s.store.CreateSession(ctx, tokenHash(token), u.ID, expires)
	return token, expires, err
}

// UserByToken finds the user of a valid session, or returns ErrNoSession.
func (s *Service) UserByToken(ctx context.Context, token string) (User, error) {
	return s.store.UserBySession(ctx, tokenHash(token), s.now())
}

func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.DeleteSession(ctx, tokenHash(token))
}

func tokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
