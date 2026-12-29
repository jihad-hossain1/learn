package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
)

// User has no JSON tags on purpose: it's never sent to a client.
type User struct {
	ID           string
	Email        string
	Role         string
	PasswordHash []byte
}

type session struct {
	email   string
	expires time.Time
}

// Auth keeps users and sessions in memory. It knows nothing about HTTP.
type Auth struct {
	now       func() time.Time
	dummyHash []byte // compared when the email is unknown

	mu       sync.Mutex
	users    map[string]User      // key: email
	sessions map[[32]byte]session // key: SHA-256 of the token
}

func NewAuth(now func() time.Time) (*Auth, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcryptCost)
	if err != nil {
		return nil, err
	}
	return &Auth{
		now:       now,
		dummyHash: dummy,
		users:     map[string]User{},
		sessions:  map[[32]byte]session{},
	}, nil
}

func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Register creates a user. The caller decides the role, never the client.
func (a *Auth) Register(email, password, role string) (User, error) {
	email = normalizeEmail(email)
	bad := problems{}
	addr, err := mail.ParseAddress(email)
	bad.check(err == nil && addr.Address == email, "email", "is not a valid email address")
	bad.check(utf8.RuneCountInString(password) >= 10, "password", "must be at least 10 characters")
	bad.check(len(password) <= 72, "password", "is too long") // bcrypt's limit, in bytes
	if err := bad.err(); err != nil {
		return User{}, err
	}

	// Slow on purpose, so do it BEFORE taking the lock.
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.users[email]; ok {
		return User{}, ErrEmailTaken
	}
	u := User{ID: rand.Text(), Email: email, Role: role, PasswordHash: hash}
	a.users[email] = u
	return u, nil
}

// Login returns a new session token. An unknown email and a wrong password
// give the same error, after the same amount of work.
func (a *Auth) Login(email, password string) (token string, expires time.Time, err error) {
	email = normalizeEmail(email)
	a.mu.Lock()
	u, known := a.users[email]
	a.mu.Unlock()

	hash := a.dummyHash
	if known {
		hash = u.PasswordHash
	}
	err = bcrypt.CompareHashAndPassword(hash, []byte(password))
	if err != nil || !known {
		return "", time.Time{}, ErrBadLogin
	}

	token = rand.Text()
	expires = a.now().Add(sessionLifetime)
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, s := range a.sessions { // forget old sessions
		if !a.now().Before(s.expires) {
			delete(a.sessions, key)
		}
	}
	a.sessions[sha256.Sum256([]byte(token))] = session{email: email, expires: expires}
	return token, expires, nil
}

// UserByToken finds the user of a valid session.
func (a *Auth) UserByToken(token string) (User, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[sha256.Sum256([]byte(token))]
	if !ok || !a.now().Before(s.expires) {
		return User{}, false
	}
	u, ok := a.users[s.email] // looked up every time, so role changes work at once
	return u, ok
}

func (a *Auth) Logout(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, sha256.Sum256([]byte(token)))
}
