package auth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"example.com/shop/internal/shop"
)

// fakeStore keeps users and sessions in maps.
type fakeStore struct {
	users    map[string]User   // email → user
	hashes   map[string][]byte // email → password hash
	sessions map[string]session
	err      error // if set, every call fails with it
}

type session struct {
	userID  string
	expires time.Time
}

func (f *fakeStore) CreateUser(_ context.Context, u User, hash []byte) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.users[u.Email]; ok {
		return ErrEmailTaken
	}
	f.users[u.Email], f.hashes[u.Email] = u, hash
	return nil
}

func (f *fakeStore) UserByEmail(_ context.Context, email string) (User, []byte, error) {
	if f.err != nil {
		return User{}, nil, f.err
	}
	u, ok := f.users[email]
	if !ok {
		return User{}, nil, ErrNoUser
	}
	return u, f.hashes[email], nil
}

func (f *fakeStore) CreateSession(_ context.Context, hash []byte, userID string, expires time.Time) error {
	f.sessions[string(hash)] = session{userID, expires}
	return f.err
}

func (f *fakeStore) UserBySession(_ context.Context, hash []byte, now time.Time) (User, error) {
	if f.err != nil {
		return User{}, f.err
	}
	s, ok := f.sessions[string(hash)]
	if !ok || !s.expires.After(now) {
		return User{}, ErrNoSession
	}
	for _, u := range f.users {
		if u.ID == s.userID {
			return u, nil
		}
	}
	return User{}, ErrNoSession
}

func (f *fakeStore) DeleteSession(_ context.Context, hash []byte) error {
	delete(f.sessions, string(hash))
	return f.err
}

func (f *fakeStore) DeleteOldSessions(_ context.Context, now time.Time) error {
	for hash, s := range f.sessions {
		if !s.expires.After(now) {
			delete(f.sessions, hash)
		}
	}
	return f.err
}

const (
	email    = "rahim@example.com"
	password = "rahim's password"
)

type testAuth struct {
	*Service
	store *fakeStore
	now   time.Time // the test moves this clock
}

// newAuth has one user, Rahim.
func newAuth(t *testing.T) *testAuth {
	t.Helper()
	a := &testAuth{
		store: &fakeStore{users: map[string]User{}, hashes: map[string][]byte{}, sessions: map[string]session{}},
		now:   time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC),
	}
	var err error
	a.Service, err = newService(a.store, func() time.Time { return a.now }, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Register(t.Context(), email, password, RoleUser); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *testAuth) login(t *testing.T) (token string) {
	t.Helper()
	token, _, err := a.Login(t.Context(), email, password)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestRegisterRules(t *testing.T) {
	tests := []struct {
		name, email, password string
		want                  string // the field with a problem
	}{
		{"no email", "", password, "email"},
		{"not an email", "karim", password, "email"},
		{"with a name", "Karim <karim@example.com>", password, "email"},
		{"email too long", strings.Repeat("k", 243) + "@example.com", password, "email"},
		{"9 characters", "karim@example.com", "123456789", "password"},
		{"9 characters in Bangla", "karim@example.com", strings.Repeat("ক", 9), "password"},
		{"too long for bcrypt", "karim@example.com", strings.Repeat("x", 73), "password"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newAuth(t)
			_, err := a.Register(t.Context(), tt.email, tt.password, RoleUser)
			var invalid *shop.InvalidError
			if !errors.As(err, &invalid) || len(invalid.Fields) != 1 || invalid.Fields[tt.want] == "" {
				t.Errorf("error = %v, want a problem with %s", err, tt.want)
			}
			if len(a.store.users) != 1 {
				t.Error("the user was saved")
			}
		})
	}
}

func TestSameEmailTwice(t *testing.T) {
	_, err := newAuth(t).Register(t.Context(), "  RAHIM@example.com ", password, RoleUser)
	if !errors.Is(err, ErrEmailTaken) {
		t.Errorf("error = %v, want ErrEmailTaken", err)
	}
}

func TestLogin(t *testing.T) {
	a := newAuth(t)
	u, err := a.UserByToken(t.Context(), a.login(t))
	if err != nil || u.Email != email || u.Role != RoleUser {
		t.Errorf("got %+v, %v", u, err)
	}

	// A stranger must not find out who has an account.
	for _, address := range []string{email, "nobody@example.com"} {
		if _, _, err := a.Login(t.Context(), address, "wrong password"); err != ErrBadLogin { //nolint:errorlint // exactly the same
			t.Errorf("login as %s: %v, want exactly ErrBadLogin", address, err)
		}
	}
	// ... not even with a stopwatch, so the dummy must be as expensive as a real hash.
	real, err1 := bcrypt.Cost(a.store.hashes[email])
	dummy, err2 := bcrypt.Cost(a.dummyHash)
	if err1 != nil || err2 != nil || real != dummy {
		t.Errorf("cost of a real hash: %d, of the dummy: %d (%v, %v)", real, dummy, err1, err2)
	}
}

func TestSecretsAreNotStored(t *testing.T) {
	a := newAuth(t)
	token := a.login(t)
	if bytes.Contains(a.store.hashes[email], []byte(password)) {
		t.Error("the password is in the database")
	}
	if _, ok := a.store.sessions[token]; ok {
		t.Error("the token is in the database")
	}
}

func TestSessionEnds(t *testing.T) {
	a := newAuth(t)
	check := func(token string, want error) {
		t.Helper()
		if _, err := a.UserByToken(t.Context(), token); !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	token := a.login(t)
	a.now = a.now.Add(24*time.Hour - time.Second)
	check(token, nil)
	a.now = a.now.Add(time.Second)
	check(token, ErrNoSession)

	token = a.login(t) // this also cleans up
	if n := len(a.store.sessions); n != 1 {
		t.Errorf("%d sessions, want only the new one", n)
	}
	if err := a.Logout(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	check(token, ErrNoSession)
}

// If the database is down, nobody has a wrong password.
func TestStoreDown(t *testing.T) {
	a := newAuth(t)
	a.store.err = errors.New("connection refused")
	_, _, loginErr := a.Login(t.Context(), email, password)
	_, registerErr := a.Register(t.Context(), "karim@example.com", password, RoleUser)
	_, tokenErr := a.UserByToken(t.Context(), "token")
	for _, err := range []error{loginErr, registerErr, tokenErr} {
		if !errors.Is(err, a.store.err) {
			t.Errorf("error = %v, want the one of the store", err)
		}
	}
}

func TestUserInLog(t *testing.T) {
	log := &bytes.Buffer{}
	slog.New(slog.NewTextHandler(log, nil)).Info("hello", "user", User{ID: "U-1", Email: email, Role: RoleUser})
	if got := log.String(); strings.Contains(got, email) || !strings.Contains(got, "user.id=U-1") {
		t.Errorf("log = %s", got)
	}
}
