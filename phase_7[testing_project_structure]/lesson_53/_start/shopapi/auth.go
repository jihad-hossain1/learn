package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"example.com/shop/shopapi/db"
	"golang.org/x/crypto/bcrypt"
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
)

// User has no JSON tags on purpose: it's never sent to a client.
type User struct {
	ID    string
	Email string
	Role  string
}

// Auth keeps users and sessions in the database. It knows nothing about HTTP.
type Auth struct {
	q         *db.Queries
	now       func() time.Time
	dummyHash []byte // compared when the email is unknown
}

func NewAuth(q *db.Queries, now func() time.Time) (*Auth, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcryptCost)
	if err != nil {
		return nil, err
	}
	return &Auth{q: q, now: now, dummyHash: dummy}, nil
}

func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Register creates a user. The caller decides the role, never the client.
func (a *Auth) Register(ctx context.Context, email, password, role string) (User, error) {
	email = normalizeEmail(email)
	bad := problems{}
	addr, err := mail.ParseAddress(email)
	bad.check(err == nil && addr.Address == email, "email", "is not a valid email address")
	bad.check(len(email) <= 254, "email", "is too long") // the longest that mail servers accept
	bad.check(utf8.RuneCountInString(password) >= 10, "password", "must be at least 10 characters")
	bad.check(len(password) <= 72, "password", "is too long") // bcrypt's limit, in bytes
	if err := bad.err(); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}

	u := User{ID: rand.Text(), Email: email, Role: role}
	err = a.q.CreateUser(ctx, db.CreateUserParams{ID: u.ID, Email: u.Email, Role: u.Role, PasswordHash: hash})
	if isUniqueViolation(err) { // don't ask first: just try (Lesson 41)
		return User{}, ErrEmailTaken
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

// Login returns a new session token. An unknown email and a wrong password
// give the same error, after the same amount of work.
func (a *Auth) Login(ctx context.Context, email, password string) (token string, expires time.Time, err error) {
	u, err := a.q.UserByEmail(ctx, normalizeEmail(email))
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, err // the database has a problem, not the user
	}
	hash := a.dummyHash
	if known {
		hash = u.PasswordHash
	}
	err = bcrypt.CompareHashAndPassword(hash, []byte(password))
	if err != nil || !known {
		return "", time.Time{}, ErrBadLogin
	}

	if err := a.q.DeleteOldSessions(ctx, a.now()); err != nil {
		return "", time.Time{}, err
	}
	token = rand.Text()
	expires = a.now().Add(sessionLifetime)
	err = a.q.CreateSession(ctx, db.CreateSessionParams{TokenHash: tokenHash(token), UserID: u.ID, ExpiresAt: expires})
	return token, expires, err
}

// UserByToken finds the user of a valid session, or returns ErrNoSession.
func (a *Auth) UserByToken(ctx context.Context, token string) (User, error) {
	u, err := a.q.UserBySession(ctx, db.UserBySessionParams{TokenHash: tokenHash(token), Now: a.now()})
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoSession
	}
	return User{ID: u.ID, Email: u.Email, Role: u.Role}, err
}

func (a *Auth) Logout(ctx context.Context, token string) error {
	return a.q.DeleteSession(ctx, tokenHash(token))
}

func tokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
