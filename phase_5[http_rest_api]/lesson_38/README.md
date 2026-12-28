# **Phase 5 — HTTP / REST API**

## **Lesson 38: Authentication**

Phase 5

Lesson 38 of 40 (Phase 5: 5 of 7)

Advanced

Right now, anyone who can reach your API can delete every product. This lesson adds the two checks every real system needs:

- **Authentication:** *who* are you? If we don't know: `401 Unauthorized`
- **Authorization:** are you *allowed* to do this? If not: `403 Forbidden`

(The name of 401 is a historical mistake. It really means "not logged in".)

Security code is special in one way: **when it's wrong, it still works**. Login succeeds, tests pass, and nobody notices until someone abuses it. So this lesson shows the attack next to each rule. And the most important rule is to use well-known building blocks and never invent your own cryptography.

Node.js comparison:

| Node.js                                    | Go                                                   |
| ------------------------------------------ | ---------------------------------------------------- |
| `bcrypt.hash(pw, 12)` / `bcrypt.compare`   | `bcrypt.GenerateFromPassword` / `CompareHashAndPassword` |
| `crypto.randomBytes(32).toString("hex")`   | `rand.Text()` from `crypto/rand`                     |
| `express-session`                          | A small session store, written below                 |
| `jsonwebtoken`                             | `github.com/golang-jwt/jwt/v5`                       |
| `crypto.timingSafeEqual`                   | `subtle.ConstantTimeCompare`                         |
| `req.user` (Passport)                      | A value in the request's `context`                   |
| `csurf`                                    | `http.CrossOriginProtection` (Go 1.25)               |

### **What you'll learn**

- Storing passwords with bcrypt
- A login that doesn't reveal who has an account
- Sessions with random tokens
- JWTs: what they are, how to check them safely, and when to use which
- Cookies and CSRF
- Middleware for "logged in" and "administrator"
- The most common authorization bug
- **Project:** login and roles for the product API

### **Before you start**

Two packages come from outside the standard library. Run this in the lesson's folder:

```
go get golang.org/x/crypto@v0.47.0
go get github.com/golang-jwt/jwt/v5@v5.3.0
```

(These versions work with Go 1.25. The project needs only the first. For real projects, use the newest version your Go supports: security packages should be kept up to date.)

## **1. Storing passwords**

Assume that one day your database will be stolen. What will the thief find?

| Stored as               | Result |
| ----------------------- | --- |
| Plain text              | Every password, at once. Many people use the same one for their email |
| SHA-256                 | A graphics card tries **billions** per second. Most passwords fall quickly |
| bcrypt, scrypt, argon2id | Slow **on purpose**: only a few tries per second for each processor core |

SHA-256 is made to be fast. For passwords, you want slow.

```go
import "golang.org/x/crypto/bcrypt"

h1, err := bcrypt.GenerateFromPassword([]byte("correct horse battery"), 12)
if err != nil {
	fmt.Println(err)
	return
}
h2, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery"), 12)
fmt.Println(string(h1))
fmt.Println(string(h2))
fmt.Println("right:", bcrypt.CompareHashAndPassword(h1, []byte("correct horse battery")))
fmt.Println("wrong:", bcrypt.CompareHashAndPassword(h1, []byte("correct horse")))
```

```
$2a$12$iWIZGIoW1L37ag90WOFFA.TE57Oa3gRi1qv1lV29h5tFYp91NpE9.
$2a$12$mCIfAFFJhDsmVOptBLDd9.qBul4GFK/kyFg2MGVXfNmy/e7/nvoD.
right: <nil>
wrong: crypto/bcrypt: hashedPassword is not the hash of the given password
```

- **The same password gives different hashes**, because each one contains a random **salt**. The thief must attack every user separately
- The hash contains everything needed to check it: version (`2a`), cost (`12`), salt and result. Store it in one text column
- **You can't compare hashes with `==`.** Always use `CompareHashAndPassword`
- You can't turn a hash back into a password. That's why real sites send a reset link and never your old password

### **The cost**

Each step up doubles the time:

```
cost 10 took 51ms
cost 12 took 207ms
cost 14 took 822ms
```

Choose one that takes about 100 to 300ms on your server. Your users won't notice, while an attacker needs that long for **every guess**.

**bcrypt reads at most 72 bytes.** Go refuses longer passwords with an error instead of silently ignoring the rest:

```
bcrypt: password length exceeds 72 bytes
```

Check that yourself first, and note that it's bytes, not characters (Lesson 11). If you start from zero with no such limit in mind, argon2id (`golang.org/x/crypto/argon2`) is the more modern choice, but it has more settings to get right.

**Password rules:** a minimum **length** helps (the project uses 10). Rules like "one capital letter and one symbol" mostly produce `Password1!`.

## **2. A login that doesn't talk too much**

```json
{"error": "no user with this email"}     ← don't
{"error": "wrong password"}              ← don't
{"error": "wrong email or password"}     ← do
```

The first two let an attacker find out who has an account.

There's a more hidden version of the same leak: **time**. If you return at once for an unknown email but spend 200ms on bcrypt for a known one, a stopwatch reveals the answer. So the project compares with a **dummy hash** when the user doesn't exist. Measured, in seconds:

```
known email, wrong password:  0.206  0.206  0.206  0.206  0.207
unknown email:                0.205  0.206  0.206  0.206  0.206
```

(Registration still tells people that an email is taken. Sites that must hide that too always answer "check your inbox" and send the rest by email.)

**Slow logins are also a weakness.** Someone sending thousands of login requests keeps your processor busy with bcrypt, and tries passwords at the same time. A public login needs a **rate limit**: Exercise 3 and Lesson 61.

## **3. Sessions**

HTTP remembers nothing, so after the login the client needs something to show with every request. The simplest and safest thing is a **random token**:

```go
token := rand.Text() // crypto/rand: 26 characters, at least 128 random bits
```

```
5MGJWWBRKNQOM7AXUQ3AII6LH4
```

The server keeps a table: token → user and expiry time. The token itself means nothing. It's only a key to that table.

- **Always `crypto/rand`, never `math/rand`** for anything secret
- **Every session expires**
- **Logout deletes it** on the server, and it stops working at once
- **Store only a hash of the token.** Then a stolen session table can't be used to log in. Plain SHA-256 is fine **here**, because the token is long and random, so there's nothing to guess. Passwords are different: people choose them

The client sends it in a header:

```
Authorization: Bearer 5MGJWWBRKNQOM7AXUQ3AII6LH4
```

**Bearer** means that whoever holds it is let in. So: always HTTPS, never in a URL (URLs end up in logs and in the browser's history), and never in your logs.

### **Comparing secrets**

`==` stops at the first different character, so the time it takes says something about how much was right. When you compare a secret directly, such as Lesson 37's API key:

```go
ok := subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
```

## **4. JWTs**

A JWT (JSON Web Token) contains the data **itself**, plus a signature that only the server can make:

```
header.payload.signature
```

```go
type Claims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

func sign(key []byte, user, role string, lifetime time.Duration) (string, error) {
	claims := Claims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   user,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(lifetime)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key)
}

func verify(key []byte, token string) (Claims, error) {
	var claims Claims
	_, err := jwt.ParseWithClaims(token, &claims,
		func(*jwt.Token) (any, error) { return key, nil },
		jwt.WithValidMethods([]string{"HS256"}), // never trust the token's own "alg"
		jwt.WithExpirationRequired(),
	)
	return claims, err
}
```

### **Anyone can read it**

```go
key := []byte(rand.Text() + rand.Text())
token, err := sign(key, "rahim", "user", 15*time.Minute)
// ... check err ...
parts := strings.Split(token, ".")
payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
fmt.Println(string(payload)) // no key needed
```

```
{"role":"user","sub":"rahim","exp":1798454886}
```

It's **signed, not encrypted**. Never put anything secret in it.

### **But nobody can change it**

```go
claims, err := verify(key, token)
fmt.Println(claims.Subject, claims.Role, err)

// Make myself an administrator, and keep the old signature:
forged := base64.RawURLEncoding.EncodeToString(
	[]byte(strings.Replace(string(payload), `"user"`, `"admin"`, 1)))
_, err = verify(key, parts[0]+"."+forged+"."+parts[2])
fmt.Println("changed:", errors.Is(err, jwt.ErrTokenSignatureInvalid))

// Say that no signature is needed:
none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
_, err = verify(key, none+"."+forged+".")
fmt.Println("alg none rejected:", err != nil)

old, _ := sign(key, "rahim", "user", -time.Minute)
_, err = verify(key, old)
fmt.Println("expired:", errors.Is(err, jwt.ErrTokenExpired))
```

```
rahim user <nil>
changed: true
alg none rejected: true
expired: true
```

`alg: none` was a real hole in several JWT libraries: the **attacker's token** decided how it would be checked. That's what `WithValidMethods` is for.

### **Session or JWT?**

|                               | Session token                     | JWT |
| ----------------------------- | --------------------------------- | --- |
| Check needs                   | A lookup in a store               | Only the key |
| Logout, block a user          | **Works at once**                 | Not until it expires, unless you add a lookup |
| Change of role                | Works at once                     | The old role stays in the token |
| If something is misconfigured | Little to misconfigure            | Several classic mistakes |
| Good for                      | **Your own web and mobile apps**  | Many services that trust one login service |

**Use sessions by default.** "JWTs scale better" is rarely your problem: a database looks up a session in about a millisecond. If you do use JWTs, keep them short (5 to 15 minutes) and combine them with a refresh token that's stored on the server, so that you can revoke it.

## **5. Cookies and CSRF**

A mobile app or another server sends the `Authorization` header. For a **web page**, a cookie is usually safer, because JavaScript doesn't have to be able to read it:

```go
http.SetCookie(w, &http.Cookie{
	Name:     "__Host-session",
	Value:    token,
	Path:     "/",
	MaxAge:   24 * 60 * 60, // seconds
	HttpOnly: true,         // JavaScript can't read it, so injected scripts can't steal it
	Secure:   true,         // only sent over HTTPS
	SameSite: http.SameSiteLaxMode, // not sent with most requests from other sites
})
```

(The `__Host-` prefix makes the browser enforce `Secure` and `Path=/`, and tie the cookie to this exact host.) Read it with `r.Cookie("__Host-session")`.

Cookies have one danger of their own. The browser adds them **by itself**, even when a different website causes the request. That's **CSRF**: `evil.example` contains a hidden form that posts to `bank.example/transfer`, and your cookie goes along with it.

Go 1.25 has the defence built in:

```go
protection := http.NewCrossOriginProtection()
handler := protection.Handler(mux)
```

It uses headers that browsers send by themselves (`Sec-Fetch-Site`, `Origin`) and refuses unsafe methods from other origins:

```
/transfer from same-origin → 401 please log in
/login from same-origin → 200
/transfer from same-origin → 200 money sent
/transfer from cross-site → 403 cross-origin request detected from Sec-Fetch-Site header
```

`GET` requests are always let through, which is one more reason why a `GET` must never change anything. If your page lives on another origin, add it with `protection.AddTrustedOrigin(...)`.

With an `Authorization` header there's no CSRF, because the browser never adds that header on its own. The project uses the header.

## **6. Middleware for users and roles**

Three steps: find the token, find the user, put the user into the context.

```go
func (s *Server) loggedIn(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		token, ok := bearerToken(r)
		if !ok {
			return newError(http.StatusUnauthorized, "login_required", "please log in")
		}
		u, ok := s.auth.UserByToken(token)
		if !ok {
			return newError(http.StatusUnauthorized, "invalid_token", "please log in again")
		}
		return next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	}
}
```

This one wraps a Lesson 36 `handler`, the kind that returns an error, so it can simply `return` its own.

`admin` is built **on top of** `loggedIn`, so the order can't be mixed up:

```go
func (s *Server) admin(next handler) handler {
	return s.loggedIn(func(w http.ResponseWriter, r *http.Request) error {
		if u, ok := currentUser(r.Context()); !ok || u.Role != RoleAdmin {
			return newError(http.StatusForbidden, "forbidden", "only administrators may do this")
		}
		return next(w, r)
	})
}
```

### **Per route, not around everything**

Lesson 37 kept a place for authentication at the end of the chain. We wrap the **routes** instead, for two reasons:

- The route table then shows who may do what, and a missing check is easy to spot
- A global one would pass a copy of the request to the mux, and the logger outside it would lose `r.Pattern` (Lesson 37, Section 5)

## **7. The most common authorization bug**

```go
// GET /orders/{id}, for logged-in users
order, err := s.store.Order(r.PathValue("id"))
if err != nil {
	return err
}
return writeJSON(w, http.StatusOK, order)
```

The user **is** logged in. But is it **their** order? Changing `/orders/1001` to `/orders/1002` shows somebody else's name, address and phone number. This is called broken object level authorization (or IDOR), and it's number one on the OWASP list of API security risks. No middleware can catch it, because only this handler knows what an order is:

```go
u, _ := currentUser(r.Context())
if order.UserID != u.ID && u.Role != RoleAdmin {
	return ErrNotFound // not 403: don't even confirm that it exists
}
```

**For every route with an `{id}`, ask: whose is it?** The best place for the check is the query itself: `WHERE id = $1 AND user_id = $2` (Phase 6).

## **8. Practical project — Login and roles for the product API**

| Route                              | Who |
| ---------------------------------- | --- |
| `POST /register`, `POST /login`    | Everyone |
| `POST /logout`, `GET /me`          | Logged in |
| `GET /products`, `GET /products/{id}` | Everyone |
| `POST`, `PUT`, `PATCH`, `DELETE` on products | Administrators |

Start from Lesson 37's project:

```
cp -r ../lesson_37/productapi .
go get golang.org/x/crypto@v0.47.0
```

**1. Add `productapi/auth.go`** — users, passwords and sessions, with no idea that HTTP exists

```go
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
```

**2. Add `productapi/authhttp.go`** — the HTTP side

```go
package main

import (
	"context"
	"net/http"
	"strings"
	"time"
)

type userKey struct{}

// currentUser returns the logged-in user. It's only set behind loggedIn or admin.
func currentUser(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey{}).(User)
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
		u, ok := s.auth.UserByToken(token)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			return newError(http.StatusUnauthorized, "invalid_token", "please log in again")
		}
		return next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	}
}

// admin runs next only for administrators.
func (s *Server) admin(next handler) handler {
	return s.loggedIn(func(w http.ResponseWriter, r *http.Request) error {
		if u, ok := currentUser(r.Context()); !ok || u.Role != RoleAdmin {
			return newError(http.StatusForbidden, "forbidden", "only administrators may do this")
		}
		return next(w, r)
	})
}

type CredentialsRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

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
	u, err := s.auth.Register(req.Email, req.Password, RoleUser)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, UserResponse{u.ID, u.Email, u.Role})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[CredentialsRequest](w, r)
	if err != nil {
		return err
	}
	token, expires, err := s.auth.Login(req.Email, req.Password)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store") // never keep a token in a cache
	return writeJSON(w, http.StatusOK, LoginResponse{token, expires.UTC()})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) error {
	if token, ok := bearerToken(r); ok {
		s.auth.Logout(token)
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
```

**3. In `productapi/server.go`**, add a field to `Server`:

```go
type Server struct {
	store Store
	auth  *Auth
	now   func() time.Time
}
```

and replace `Routes` (this also removes Lesson 37's `/panic` route):

```go
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Every route says who may use it.
	mux.Handle("POST /register", public(s.handleRegister))
	mux.Handle("POST /login", public(s.handleLogin))
	mux.Handle("POST /logout", s.loggedIn(s.handleLogout))
	mux.Handle("GET /me", s.loggedIn(s.handleMe))

	mux.Handle("GET /products", public(s.handleList))
	mux.Handle("GET /products/{id}", public(s.handleGet))
	mux.Handle("POST /products", s.admin(s.handleCreate))
	mux.Handle("PUT /products/{id}", s.admin(s.handleReplace))
	mux.Handle("PATCH /products/{id}", s.admin(s.handlePatch))
	mux.Handle("DELETE /products/{id}", s.admin(s.handleDelete))
	return jsonErrors(mux)
}

// public marks a route that needs no login.
func public(h handler) handler { return h }
```

**4. In `productapi/errors.go`**, add two cases to `writeError`, just before `default:`

```go
case errors.Is(err, ErrEmailTaken):
	apiErr = newError(http.StatusConflict, "email_taken", "this email is already registered")
case errors.Is(err, ErrBadLogin):
	apiErr = newError(http.StatusUnauthorized, "bad_login", "wrong email or password")
```

**5. In `productapi/main.go`**, replace the line `api := &Server{...}` with:

```go
auth, err := NewAuth(time.Now)
if err != nil {
	logger.Error("prepare authentication", "error", err)
	os.Exit(1)
}
// The first administrator comes from the environment, never from the code.
if email := os.Getenv("ADMIN_EMAIL"); email != "" {
	if _, err := auth.Register(email, os.Getenv("ADMIN_PASSWORD"), RoleAdmin); err != nil {
		logger.Error("create administrator", "error", err)
		os.Exit(1)
	}
}

api := &Server{store: NewMemoryStore(), auth: auth, now: time.Now}
```

### **Run the project**

```
ADMIN_EMAIL=admin@example.com ADMIN_PASSWORD='admin long password' go run ./productapi
```

(On the command line this is only for practice, because the password ends up in your shell's history. Lesson 56 covers real secrets. If you use `-race`, the start takes several seconds, because the race detector makes bcrypt far slower. Lower `bcryptCost` to 4 while you test with it.)

**Register and log in:**

```
$ curl --json '{"email":"rahim@example.com","password":"short"}' http://localhost:8080/register
{"error":"some fields are not valid","code":"invalid_fields","fields":{"password":"must be at least 10 characters"}}

$ curl --json '{"email":" Rahim@Example.com","password":"a long password"}' http://localhost:8080/register
{"id":"6L6JYUFL7IDAAXOWFNQHOULYHF","email":"rahim@example.com","role":"user"}

$ curl --json '{"email":"rahim@example.com","password":"a long password"}' http://localhost:8080/register
{"error":"this email is already registered","code":"email_taken"}

$ curl --json '{"email":"eve@example.com","password":"a long password","role":"admin"}' http://localhost:8080/register
{"error":"some fields are not valid","code":"invalid_fields","fields":{"role":"unknown field"}}

$ curl --json '{"email":"rahim@example.com","password":"wrong password"}' http://localhost:8080/login
{"error":"wrong email or password","code":"bad_login"}

$ curl --json '{"email":"nobody@example.com","password":"wrong password"}' http://localhost:8080/login
{"error":"wrong email or password","code":"bad_login"}

$ curl --json '{"email":"rahim@example.com","password":"a long password"}' http://localhost:8080/login
{"token":"7HMQXUWVJ7FOJIOQVGGYH3YBD6","expires":"2026-12-29T10:33:11.302865484Z"}
```

The last two failed logins are identical, although only one of the emails exists. And the attempt to register as an administrator fails, because `CredentialsRequest` has no `role` field (Lesson 36, Section 4).

**Use the API.** Put the tokens from two logins into shell variables:

```
USER_TOKEN=...  # rahim's token
ADMIN_TOKEN=... # admin's token
```

```
$ curl http://localhost:8080/products
[]

$ curl -i --json '{"id":"LAP-1","name":"Laptop","category":"computers","price":74500}' http://localhost:8080/products
HTTP/1.1 401 Unauthorized
Content-Type: application/json
Vary: Origin
Www-Authenticate: Bearer
X-Request-Id: L5RTBNYX2LFUDLHOJFWWOXWLWE
Date: Mon, 28 Dec 2026 10:33:11 GMT
Content-Length: 50

{"error":"please log in","code":"login_required"}

$ curl --json '{"id":"LAP-1","name":"Laptop","category":"computers","price":74500}' -H "Authorization: Bearer $USER_TOKEN" http://localhost:8080/products
{"error":"only administrators may do this","code":"forbidden"}

$ curl --json '{"id":"LAP-1","name":"Laptop","category":"computers","price":74500}' -H "Authorization: Bearer $ADMIN_TOKEN" http://localhost:8080/products
{"id":"LAP-1","name":"Laptop","category":"computers","price":74500,"stock":0,"createdAt":"2026-12-28T10:33:11.74391017Z"}

$ curl -H "Authorization: Bearer $USER_TOKEN" http://localhost:8080/me
{"id":"6L6JYUFL7IDAAXOWFNQHOULYHF","email":"rahim@example.com","role":"user"}

$ curl -X POST -H "Authorization: Bearer $USER_TOKEN" http://localhost:8080/logout

$ curl -H "Authorization: Bearer $USER_TOKEN" http://localhost:8080/me
{"error":"please log in again","code":"invalid_token"}
```

Nobody, then a normal user, then an administrator: 401, 403, 201. After the logout, the same token is worthless.

### **Tested under load**

60 clients at once registered, logged in, used and closed their sessions, with 30 email addresses used twice each. Exactly 30 registrations succeeded and 30 got a 409, every logout worked at once, and the race detector reported nothing.

### **What did we practice?**

- **Hashing happens before the lock.** Holding the mutex for 200ms would make every other request wait (Lesson 33)
- **"Is the email free?" and "save the user" happen under one lock**, after the hashing. That's why two registrations at the same moment can't both succeed
- **`User` is never sent.** `UserResponse` is a separate type, so the password hash can't leak by accident
- **Roles are looked up for every request.** Take someone's admin role away, and it works immediately
- **The first administrator comes from the environment.** There's no way to become one through the API
- **`public(...)` does nothing**, but it makes "no login needed" a decision you can see. A route without any of the three words stands out
- **`Auth` doesn't import `net/http`.** In Phase 6 it gets a database, and `authhttp.go` stays as it is
- **Lesson 34's client works** with a real token: `NewClient(url, token, httpClient)`

**What a real system adds:** a rate limit, a password reset by email, confirmed email addresses, and a second factor. For many projects, a login service (Keycloak, Auth0, "Sign in with Google" through OpenID Connect) is the better choice. Now you know what it does for you.

## **9. Common mistakes**

| Mistake                                              | Fix |
| ---------------------------------------------------- | --- |
| Passwords in plain text, or with SHA-256             | bcrypt or argon2id |
| "No user with this email"                            | One message for both cases, and the same amount of work |
| `math/rand` for tokens                               | `crypto/rand` |
| Tokens or passwords in logs or URLs                  | Neither, ever |
| JWT without a fixed method or an expiry time         | `WithValidMethods` and `WithExpirationRequired` |
| Secret data in a JWT                                 | Anyone can read it |
| Signing key in the source code                       | Environment or a secret store (Lesson 56) |
| A role taken from the request body                   | The server decides |
| Checking "logged in" but not "is it theirs?"         | Compare the owner in every `{id}` route |
| 403 where 401 belongs                                | 401: who are you? 403: I know you, but no |
| Hiding the button instead of checking on the server  | Anyone can use `curl` |
| Cookies without `HttpOnly`, `Secure`, `SameSite`     | Set all three |
| Your own cryptography                                | Don't |

## **10. Practice exercises**

### **Exercise 1 — Change the password**

Add `POST /me/password` with the old and the new password. Afterwards, **all other** sessions of that user must be closed, but not the current one. Why ask for the old password when the user is already logged in?

### **Exercise 2 — My orders**

Add orders that belong to a user: `POST /orders`, `GET /orders` (only my own) and `GET /orders/{id}`. Prove with `curl` that Rahim can't read Karim's order. What should an administrator see?

### **Exercise 3 — Slow down attackers**

After 5 failed logins for one email within 15 minutes, answer `429` with a `Retry-After` header, **before** running bcrypt. Reset the count after a successful login. How could an attacker abuse this to lock somebody else out?

### **Exercise 4 — Sliding sessions**

Extend a session when it's used during its last 12 hours, but never beyond 30 days after the login. Test it by injecting `now`, without any `Sleep`.

### **Exercise 5 — JWT version**

Write a second implementation that uses JWTs instead of sessions, behind a small interface that `loggedIn` uses. Then log out and try the old token. What would you have to add to make logout work, and what's left of the JWT's advantage then?

### **Exercise 6 — Find the holes**

```go
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	email, pw := r.URL.Query().Get("email"), r.URL.Query().Get("password")
	log.Printf("login %s %s", email, pw)
	u, ok := s.users[email]
	if !ok {
		http.Error(w, "unknown email", 404)
		return
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(pw))) != u.Hash {
		http.Error(w, "wrong password", 401)
		return
	}
	token := fmt.Sprint(u.ID, "-", mathrand.Intn(1000000))
	s.sessions[token] = u
	http.SetCookie(w, &http.Cookie{Name: "session", Value: token})
}
```

There are at least eight.

### **Bonus — Extend the project**

1. Cookie login for a web page: set the cookie from Section 5, accept it in `loggedIn`, and add `CrossOriginProtection` with your page's origin as trusted. What else does CORS need for that? (Look up `Access-Control-Allow-Credentials`)
2. `GET /admin/users` and `PUT /admin/users/{id}/role`. An administrator must not be able to remove the **last** administrator
3. API keys for other programs: created once, shown once, stored as a hash, with a name and the date of last use

## **Phase 5 progress**

**HTTP / REST API**

# **5/7**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server ✅
- 36\. JSON APIs Done Right ✅
- 37\. Middleware ✅
- 38\. Authentication ✅
- 39\. Server Hardening
- 40\. Routers & Frameworks + Phase 5 capstone

Next lesson — **Lesson 39: Server Hardening**: the timeouts every public server needs, how slow clients can bring one down, and a graceful shutdown that finishes running requests before it exits.
