# **Phase 7 — Testing + Project Structure**

## **Lesson 54: Tooling + Phase 7 Capstone**

Phase 7

Lesson 54 of 54 (Phase 7: 7 of 7)

Intermediate

By now, you type a lot before every commit: `go vet` with a tag, `go test` with and without the database, `goimports`, sqlc in a container with four parameters. Sooner or later you'll forget one of them, and it will be the one that matters.

In this lesson, all of that becomes one command: **`make check`**. And some new helpers find mistakes that no test has found.

| Node.js                       | Go |
| ----------------------------- | --- |
| Prettier                      | `gofmt`, `goimports` |
| ESLint                        | `go vet`, `staticcheck`, `golangci-lint` |
| `"scripts"` in `package.json` | A `Makefile` |
| `devDependencies`             | `tool` lines in `go.mod` |
| `npm audit`                   | `govulncheck` |

### **What you'll learn**

- What each tool finds, and what it doesn't
- A linter configuration that helps instead of annoying you
- Letting a linter guard your architecture
- `go generate`, and noticing outdated generated code
- Known security holes in your dependencies, and in Go itself
- **Capstone:** a shop where one command says whether everything is fine

## **1. Code that passes its test**

**`report/report.go`**

```go
// Package report writes a list of web pages to a file.
package report

import (
	"fmt"
	"os"
	"strings"
)

func Save(path string, pages []string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	for i, page := range pages {
		name := strings.TrimLeft(page, "https://")
		_, err = fmt.Fprintf(f, "%d: %d\n", i, name)
	}
	f.Close()
	return nil
}
```

**`report/report_test.go`**

```go
package report

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pages.txt")
	if err := Save(path, []string{"https://shop.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}
```

It compiles. There are four mistakes in it. How many do you see?

### **`gofmt` and `goimports`: how it looks**

`gofmt` has no settings, so nobody argues about them. `goimports` does the same, and takes care of the imports. Neither of them looks for mistakes.

### **`go vet`: almost certainly wrong**

```
$ go vet ./report
report/report.go:17:32: fmt.Fprintf format %d has arg name of wrong type string
```

`go vet` only speaks when it's very sure. `go test` runs a part of it automatically, so this test wouldn't even start. Change `%d: %d` to `%d: %s`. Now `go vet` is silent and the test passes.

### **`staticcheck` and friends: probably wrong**

**`golangci-lint`** runs many linters at once, including `go vet` and `staticcheck`. Install the finished program:

```
curl -sSL https://github.com/golangci/golangci-lint/releases/download/v2.12.2/golangci-lint-2.12.2-linux-amd64.tar.gz \
  | tar xz -C ~/go/bin --strip-components=1 --wildcards '*/golangci-lint'
golangci-lint version
```

(If your shell doesn't find it: `export PATH=$PATH:~/go/bin`.)

```
$ golangci-lint run ./report
report/report.go:19:9: Error return value of `f.Close` is not checked (errcheck)
report/report.go:17:6: ineffectual assignment to err (ineffassign)
report/report.go:16:34: SA1024: cutset contains duplicate characters (staticcheck)
```

Three real bugs, and the test is green:

- **`SA1024`:** `TrimLeft` doesn't remove the **text** `https://`. It removes all **characters** `h t p s : /` from the left. `https://shop.example` becomes `op.example`! You want `strings.TrimPrefix`
- **`ineffassign`:** `err` is overwritten in every round, and nobody ever looks at it
- **`errcheck`:** if the disk is full, `Close` may be the first to notice

```go
func Save(path string, pages []string) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }() // a full disk may only show up here
	for i, page := range pages {
		name := strings.TrimPrefix(page, "https://")
		if _, err := fmt.Fprintf(f, "%d: %s\n", i, name); err != nil {
			return err
		}
	}
	return nil
}
```

The name in brackets is the linter. For the `SA` numbers, there's an explanation with examples at `staticcheck.dev/docs/checks`.

## **2. Which linters?**

`golangci-lint` knows more than a hundred. I switched on 14 additional ones for our shop, and got **76 complaints**. 47 of them came from one linter, mostly "exported method should have comment". Among the rest: "422 can be replaced by http.StatusUnprocessableEntity" in a test, and a typo that was there on purpose (`nmae`, to test unknown fields).

If a tool shouts 76 times, you stop listening, and miss the one that counts. So:

- **Start with the default five:** `errcheck`, `govet`, `ineffassign`, `staticcheck`, `unused`
- Add one only if you know **which mistake** it should find
- **Zero is the only good number.** "We always have about 20" means that nobody will see the 21st
- If a rule doesn't fit, switch it off in the configuration. If it's right, but not **here**, say why, right there:

```go
if err != ErrBadLogin { //nolint:errorlint // exactly the same
```

**`.golangci.yml`**

```yaml
version: "2"

run:
  build-tags: [integration] # look at the database tests, too

linters:
  # on top of the default ones: errcheck, govet, ineffassign, staticcheck, unused
  enable:
    - depguard  # who may import whom
    - errorlint # == and %v where errors.Is and %w belong
    - modernize # old ways of writing that have a newer, shorter one
  settings:
    errcheck:
      exclude-functions: # nothing useful can be done about these errors
        - (*database/sql.Conn).Close
        - (*database/sql.DB).Close
        - (*database/sql.Tx).Rollback
        - (io.ReadCloser).Close
    depguard:
      rules:
        shop:
          files: ["**/internal/shop/*.go"]
          list-mode: strict # everything is forbidden, except:
          allow: [$gostd]
          deny:
            - pkg: net/http
              desc: the rules know nothing about HTTP
            - pkg: database/sql
              desc: the rules know nothing about SQL
        auth:
          files: ["**/internal/auth/*.go"]
          deny:
            - pkg: net/http
              desc: auth knows nothing about HTTP
            - pkg: database/sql
              desc: use auth.Store
            - pkg: example.com/shop/internal/postgres
              desc: use auth.Store
        httpapi:
          files: ["**/internal/httpapi/*.go", "!$test"]
          deny:
            - pkg: example.com/shop/internal/postgres
              desc: use the interfaces in stores.go
            - pkg: github.com/jackc/pgx
              desc: translate the error in internal/postgres

formatters:
  exclusions:
    paths: ["^_"] # not our code: _start and _solution
  enable:
    - goimports
  settings:
    goimports:
      local-prefixes: [example.com/shop] # our own packages in a group of their own
```

**`depguard` is the interesting one.** In Lesson 53, we decided that `httpapi` doesn't know PostgreSQL. But a decision that's only written in a README is forgotten after three months. Now it's a rule:

```
internal/httpapi/health.go:8:2: import 'example.com/shop/internal/postgres' is not allowed
from list 'httpapi': use the interfaces in stores.go (depguard)
```

`!$test` means "except in tests". The tests of `httpapi` may use the real database.

## **3. Generated code**

Our Go code in `internal/postgres/db` comes from the SQL in `queries/`. Which command was that again? Write it where it belongs, in **`internal/postgres/database.go`**, above `//go:embed`:

```go
//go:generate podman run --rm -v ../..:/src:Z -w /src docker.io/sqlc/sqlc:1.32.0 generate
```

`go generate ./...` looks for such lines and runs the commands, always in the folder of the file (that's why `../..`). Three things to know:

- **No space** after `//`
- `go build` and `go test` **never** do this for you
- Commit the generated code, so that your colleagues can build without sqlc

And if somebody changes the SQL, and forgets to generate? Everything compiles and all tests pass, with the **old** SQL. For this, there's **`sqlc diff`**. It writes nothing, and fails if the two don't belong together.

## **4. Known security holes**

**`govulncheck`** compares your program with Go's list of known holes. It does more than look at version numbers: it only reports what your code **really calls**.

A tool written in Go can be a part of your project:

```
go get -tool golang.org/x/vuln/cmd/govulncheck@v1.7.0
go tool govulncheck ./...
```

`-tool` adds a line to `go.mod`, so everybody gets the same version. (For `golangci-lint`, its authors advise against it. It would bring hundreds of dependencies into your `go.mod`.)

I ran it on our shop:

```
Vulnerability #20: GO-2026-5004
    SQL Injection via placeholder confusion with dollar quoted string literals
    in github.com/jackc/pgx
    Found in: github.com/jackc/pgx/v5@v5.8.0
    Fixed in: github.com/jackc/pgx/v5@v5.9.2
...
Your code is affected by 20 vulnerabilities from 2 modules and the Go standard library.
```

**Twenty.** We've changed nothing. The versions were fine when I wrote Lesson 41, and then the world went on. Two different things have to be done:

**1. Update the modules** (three of the twenty):

```
go get github.com/jackc/pgx/v5@v5.9.2 golang.org/x/text@v0.41.0
go mod tidy
```

Then run all tests. This is the day when they pay for themselves.

**2. Update Go** (the other 17). They're in `net/http` and `crypto/tls`, and your program contains these packages. Look at your version with `go version`. Go only repairs its two newest versions. In December 2026, those are 1.27 and 1.26, so **1.25 gets no more repairs.** You can try a newer one without installing anything:

```
GOTOOLCHAIN=go1.26.12 go tool govulncheck ./...
GOTOOLCHAIN=go1.26.12 go test ./...
```

With this version, `govulncheck` finds nothing in our code. For a real server, that's a reason to update. For learning on your laptop, there's no hurry. All lessons also work with newer versions.

**`govulncheck` isn't part of `make check`.** Its result changes although your code hasn't, and a new hole in `crypto/tls` shouldn't stop you from committing a typo fix. Run it regularly, for example every night in CI (Lesson 60).

## **5. The Makefile**

`make` is from 1976, and it's installed almost everywhere. We only use a small part of it: names for commands.

```make
.PHONY: test
test: db ## All tests, with PostgreSQL
	go test -tags integration ./...
```

- **`test`** is the name. You call it with `make test`
- **`db`** must be done first
- **The line below begins with a TAB.** With spaces, you get `missing separator`, the most famous error message of the last 50 years
- **`.PHONY`** says that `test` isn't a file. Otherwise, `make` would do nothing as soon as a file named `test` exists
- **`@`** at the beginning: don't print the command
- **`$$`** is a normal `$` for the shell. Every line has its own shell, so `cd` only works for one line
- If a command fails, `make` stops. That's exactly what we want

## **6. Phase 7 Capstone — One command**

### **Requirements**

1. **`make check`** checks everything, and ends with an error if anything is wrong
2. It also works for a colleague who has only cloned the project: it starts the test database by itself
3. **Zero complaints** from the linter
4. `shop`, `auth` and `httpapi` each have **at least 80% coverage from unit tests**, without a database and with the race detector. `make check` fails below that
5. **`auth`** gets its own tests with a fake store. All of them together in less than a second
6. **The whole program** is tested once: start, log in, stop. Also with a database that hasn't been migrated
7. The rules from Lesson 53 about who may import whom are checked
8. Outdated generated code is noticed
9. No known holes in our modules
10. **It really finds bugs:** see "Break it on purpose"

### **Where each lesson is used**

| Lesson | In the capstone |
| ------ | --------------- |
| 48 `testing` | The table for `Register`, coverage |
| 49 Testing HTTP | A real server on a free port |
| 50 Fakes | `fakeStore` for `auth` |
| 51 Integration tests | A database for the whole program |
| 52 Benchmarks & fuzzing | The seeds run in every `make test` |
| 53 Layout & DI | Fake clock, `run(ctx, cfg, logger)`, `loadConfig` |

### **Prepare**

Continue with your shop from Lesson 53, or take the finished one:

```
cp -r _start/. .
go get github.com/jackc/pgx/v5@v5.9.2 golang.org/x/crypto@v0.47.0 golang.org/x/text@v0.41.0 github.com/pressly/goose/v3@v3.26.0
go get -tool golang.org/x/vuln/cmd/govulncheck@v1.7.0
go mod tidy
```

If `shop-test-db` is still running from an earlier lesson, that's fine.

### **Try it yourself first**

1. `.golangci.yml` from above. `golangci-lint fmt`, then `golangci-lint run`. Six complaints in the shop. Fix them
2. `sqlc.yaml` with the new paths, and the `//go:generate` line. Does `go generate ./...` leave the code unchanged?
3. Measure: `go test -cover ./internal/...`. How much does `auth` have?
4. Tests for `auth`. `bcrypt` with cost 12 is too slow. How can only the tests use a cheaper one?
5. A test that calls `run`. How does it find out the port?
6. The Makefile

### **Reference solution**

It's also in `_solution/`.

**The complaints.** In `order_test.go`, the benchmark ignores a result on purpose, so we say so: `_ = CheckLines(lines)`. The same in `serve_test.go`: `_, _ = io.WriteString(w, "order saved")`. In `fuzz_test.go` and `shop_test.go`, `ts.Server.store` can simply be `ts.store`. (But `ts.Server.orders` can't be shortened. Why?) `golangci-lint fmt` corrects the other two.

**`sqlc.yaml`**

```yaml
version: "2"
sql:
  - engine: postgresql
    schema: internal/postgres/migrations
    queries: internal/postgres/queries
    gen:
      go:
        package: db
        out: internal/postgres/db
        emit_empty_slices: true
        overrides:
          - db_type: pg_catalog.int4
            go_type: int
          - db_type: pg_catalog.int4
            nullable: true
            go_type: {type: int, pointer: true}
          - db_type: text
            nullable: true
            go_type: {type: string, pointer: true}
```

**`internal/auth/auth.go`** — a cheaper cost, only for tests

```go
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
```

`Service` gets the field `cost int`, and `Register` uses `s.cost` instead of `bcryptCost`. `newService` begins with a small letter, so no other package can choose a weak cost by accident.

**`internal/auth/auth_test.go`**

```go
package auth

import (
	"bytes"
	"context"
	"errors"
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
```

**`internal/pgtest/pgtest.go`** — `run` wants an address, not a pool. So we cut `DB` into two:

```go
// URL is the address of a new, empty shop database, only for this test.
func URL(t testing.TB) string {
	t.Helper()
	name := randomName()
	if _, err := testServer.ExecContext(t.Context(), "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dropDB(name); err != nil {
			t.Error(err)
		}
	})
	return databaseURL(name)
}

// DB is a connection pool for such a database.
func DB(t testing.TB) *sql.DB {
	t.Helper()
	pool, err := postgres.Open(t.Context(), URL(t), 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() }) // runs before dropDB
	return pool
}
```

**`cmd/shopapi/run_test.go`**

```go
//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/shop/internal/pgtest"
	"example.com/shop/internal/postgres"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// testConfig is a complete configuration, with a database of its own.
func testConfig(t *testing.T) config {
	t.Helper()
	env := map[string]string{
		"DATABASE_URL": pgtest.URL(t), "ADMIN_EMAIL": "admin@example.com", "ADMIN_PASSWORD": "admin long password",
	}
	cfg, err := loadConfig([]string{"-addr", "localhost:0"}, func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// start runs the whole program. stop is what Ctrl+C does.
func start(t *testing.T, cfg config) (url string, stop func() error) {
	t.Helper()
	logs, w := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		result <- run(ctx, cfg, slog.New(slog.NewJSONHandler(w, nil)))
		_ = w.Close()
	}()
	urls := make(chan string, 1)
	go func() { // reads until the end, or the program would block when logging
		for dec := json.NewDecoder(logs); ; {
			var line struct{ Msg, URL string }
			if dec.Decode(&line) != nil {
				return
			}
			if line.Msg == "listening" {
				urls <- line.URL
			}
		}
	}()
	stop = func() error { cancel(); return <-result }
	select {
	case url = <-urls:
		return url, stop
	case err := <-result:
		t.Fatalf("the program stopped: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the program doesn't start")
	}
	return "", nil
}

func TestProgram(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	for range 2 { // the second start finds the administrator of the first one
		url, stop := start(t, cfg)
		resp, err := http.Get(url + "/ready")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("X-Request-ID") == "" {
			t.Errorf("GET /ready = %d, %v", resp.StatusCode, resp.Header)
		}

		login := `{"email":"admin@example.com","password":"admin long password"}`
		resp, err = http.Post(url+"/login", "application/json", strings.NewReader(login))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("the administrator can't log in: %d", resp.StatusCode)
		}
		if err := stop(); err != nil {
			t.Errorf("run() = %v, want a clean stop", err)
		}
	}
}

func TestProgramMigrates(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pool, err := postgres.Open(t.Context(), cfg.databaseURL, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	migrator, err := postgres.NewMigrator(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(t.Context(), 0); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.DiscardHandler)
	if err := run(t.Context(), cfg, logger); err == nil || !strings.Contains(err.Error(), "out of date") {
		t.Fatalf("run() = %v, want: out of date", err)
	}
	cfg.migrate = true
	if err := run(t.Context(), cfg, logger); err != nil {
		t.Fatal(err)
	}
	cfg.migrate = false
	_, stop := start(t, cfg)
	if err := stop(); err != nil {
		t.Error(err)
	}
}
```

**`Makefile`**

```make
# Lines below a target must begin with a TAB, not with spaces.

export TEST_DATABASE_URL ?= postgres://learn:learn@localhost:5435/learn

SERVICES := ./internal/shop ./internal/auth ./internal/httpapi
SQLC     := podman run --rm -v .:/src:Z -w /src docker.io/sqlc/sqlc:1.32.0

.PHONY: help
help: ## Show this list
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "make %-10s %s\n", $$1, $$2 }' Makefile

.PHONY: check
check: tidy lint cover test generated ## Everything that must be fine before a commit

.PHONY: fmt
fmt: ## Format the code and sort the imports
	golangci-lint fmt

.PHONY: lint
lint: ## Look for mistakes without running anything
	golangci-lint run

.PHONY: tidy
tidy: ## Is go.mod complete, with nothing unused?
	go mod tidy -diff

.PHONY: cover
cover: ## Unit tests: no database, race detector, at least 80% per service
	@go test -race -cover $(SERVICES) | awk '{ print } /FAIL/ { bad = 1 } \
		match($$0, /[0-9.]+%/) && substr($$0, RSTART) + 0 < 80 { print "  ^ less than 80%"; bad = 1 } \
		END { exit bad }'

.PHONY: test
test: db ## All tests, with PostgreSQL
	go test -tags integration -timeout 2m ./...

.PHONY: db
db: ## Start the test database, if it isn't running
	@podman container exists shop-test-db || podman run -d --rm --name shop-test-db \
		-e POSTGRES_USER=learn -e POSTGRES_PASSWORD=learn \
		-p 127.0.0.1:5435:5432 --tmpfs /var/lib/postgresql \
		docker.io/library/postgres:18 -c fsync=off -c deadlock_timeout=50ms
	@for i in $$(seq 100); do \
		podman exec shop-test-db pg_isready -q -h 127.0.0.1 && exit 0; sleep 0.2; \
	done; echo "the test database doesn't start"; exit 1

.PHONY: db-stop
db-stop: ## Stop the test database
	podman stop shop-test-db

.PHONY: generate
generate: ## Write internal/postgres/db again from the SQL
	go generate ./...

.PHONY: generated
generated: ## Does the generated code still belong to the SQL?
	$(SQLC) diff

.PHONY: vuln
vuln: ## Known security holes in Go and in our dependencies
	go tool govulncheck ./...

.PHONY: build
build: ## Build bin/shopapi
	go build -o bin/shopapi ./cmd/shopapi
```

And a **`.gitignore`** with one line: `bin/`

### **Run it**

```
$ make check
go mod tidy -diff
golangci-lint run
0 issues.
ok  	example.com/shop/internal/shop	1.014s	coverage: 91.2% of statements
ok  	example.com/shop/internal/auth	1.558s	coverage: 90.2% of statements
ok  	example.com/shop/internal/httpapi	1.144s	coverage: 83.4% of statements
go test -tags integration -timeout 2m ./...
ok  	example.com/shop/cmd/shopapi	2.167s
ok  	example.com/shop/internal/auth	0.048s
ok  	example.com/shop/internal/httpapi	2.009s
ok  	example.com/shop/internal/postgres	0.826s
ok  	example.com/shop/internal/shop	0.002s
podman run --rm -v .:/src:Z -w /src docker.io/sqlc/sqlc:1.32.0 diff
```

About 8 seconds on my computer. (`make` alone shows a list of all commands.)

### **Break it on purpose**

A green check proves little until you've seen it red. Commit, make **one** of these changes, run `make check`, and undo it with `git checkout .`:

| Change | Caught by |
| --- | --- |
| `auth.go`: save the token itself instead of its hash | `cover`: `TestSecretsAreNotStored` |
| `httpapi/orders.go`: don't ask whose order it is | `cover`: `TestAccess` |
| `shop/product.go`: no maximum price | `cover`: `TestProductValidate` |
| `httpapi/health.go`: import `internal/postgres` | `lint`: depguard |
| `main.go`: `err == flag.ErrHelp` | `lint`: errorlint |
| `main.go`: forget `Ping` in `Deps` | `test`: `TestProgram` |
| `postgres/orders.go`: ship a cancelled order (`n < 0`) | `test`: `TestCancelOrShip` |
| `postgres/database.go`: `"22021"` → `"x"` | `test`: `TestStrangeText` |
| `queries/products.sql`: no `ORDER BY id` in `LockProducts` | `generated` |
| `auth.go`: return `ErrBadLogin` **at once** for an unknown email | **Nothing!** See Exercise 1 |

I tried all ten. Each tool finds something that the others don't. And one bug gets through, even though `auth` has 90% coverage. **Coverage tells you which lines ran. It doesn't tell you what was checked.**

### **Design notes — read these**

- **`cover` counts only unit tests.** With the database tests, the number would look better, but it should answer the question: "is the logic tested without a database?"
- **`postgres` isn't in that list.** A unit test of SQL without a database proves nothing. It has its integration tests
- **`TestProgram` starts twice.** The second start is the interesting one: the administrator already exists
- **The port:** `localhost:0` means "any free port". The program writes the real one into its log, and the test reads it there. A fixed port would fail as soon as your shop is running
- **`make tidy` changes nothing.** `go mod tidy -diff` only reports. A check should never repair anything in secret
- **`make check` runs from fast to slow.** You see a typo after two seconds

## **7. Common mistakes**

| Mistake                                     | Fix |
| ------------------------------------------- | --- |
| All linters on                              | The default ones, plus those you can justify |
| `//nolint` without a reason                 | `//nolint:name // why` |
| "We'll fix the warnings later"              | Zero, from today on |
| Everybody has a different linter version    | Pin it |
| `missing separator` in the Makefile         | A TAB, not spaces |
| Changing generated code by hand             | Change the SQL, then `make generate` |
| 100% coverage as a goal                     | Ask what a test would **catch** |
| A check that nobody has ever seen red       | Break something |
| `make check` takes 10 minutes               | Nobody will run it. Keep it short |
| `govulncheck` once, before the first release | Regularly: the list grows, not your code |

## **8. Practice exercises**

### **Exercise 1 — The one that got away**

`Login` answers at once if the email is unknown. With a stopwatch, a stranger can now find out who has an account. Write a test that notices it. `bcrypt.MinCost` takes less than a millisecond, so choose a cost where the difference is clear. How do you make sure that the test doesn't fail just because the computer is busy?

### **Exercise 2 — Before every commit**

Write a Git hook, `.git/hooks/pre-commit`, that runs `make lint cover`. Why not `make check`? And how do you give it to your colleagues, since `.git/` isn't committed?

### **Exercise 3 — A new rule**

Nobody should call `time.Now()` in `internal/auth` or `internal/shop`. Find a linter that can forbid functions, and set it up. Does it find anything?

### **Exercise 4 — What isn't tested?**

```
go test -tags integration -coverpkg=./... -coverprofile=/tmp/cover.out ./...
go tool cover -html=/tmp/cover.out
```

Find three red places. For each one: which bug could hide there? Is a test worth it?

### **Exercise 5 — Ten more bugs**

Think of three changes that `make check` might not notice, and try them. Write a test for each one that gets through.

### **Exercise 6 — Find the problems**

```make
test:
    go test ./... || true

lint:
	cd internal
	golangci-lint run --fix

check: test lint
	echo "all good"
```

There are at least five. What does `make check` say if a test fails?

### **Bonus — Faster**

Try `make -j4 check`. What becomes faster, and what does the output look like? Look for `--output-sync`. And why does `go test` sometimes print `(cached)`, even for tests with a database? Is that dangerous?

## **Phase 7 — Completion**

**Testing + Project Structure**

# **7/7 Completed**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP ✅
- 50\. Fakes & Mocks via Interfaces ✅
- 51\. Integration Tests ✅
- 52\. Benchmarks & Fuzzing ✅
- 53\. Project Layout & Dependency Injection ✅
- 54\. Tooling + Phase 7 capstone ✅

Seven lessons ago, the shop worked, and you hoped that it would stay that way. Now you know it after 8 seconds.

Next — **Phase 8: Production Go**, starting with **Lesson 55: Structured Logging**. The shop will soon run on a server where you can't watch it. When a customer writes "my order failed at half past three", the log must have the answer.
