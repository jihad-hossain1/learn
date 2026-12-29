//go:build integration

package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/logging"
	"example.com/shop/internal/pgtest"
	"example.com/shop/internal/postgres"
	"example.com/shop/internal/shop"
)

// newRealShop is wired like main.go: real store, real login, no fakes.
// Only the clock of the login comes from the test.
func newRealShop(t *testing.T, now func() time.Time) (*postgres.Store, *auth.Service, http.Handler) {
	t.Helper()
	store := pgtest.Store(t, pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10))
	users, err := auth.New(store, now)
	if err != nil {
		t.Fatal(err)
	}
	server := New(Deps{
		Products: store, Orders: store, Auth: users, Ping: store.Ping, Now: time.Now,
		Logger: slog.New(slog.DiscardHandler),
	})
	return store, users, server.Routes()
}

func TestMain(m *testing.M) { pgtest.Main(m) }

// The real store keeps the same promises as the fake.
func TestRealStore(t *testing.T) {
	t.Parallel()
	testStore(t, pgtest.Store(t))
}

const karimJSON = `{"email":"karim@example.com","password":"karim's password"}`

// One customer, from the registration to the logout.
func TestCustomerStory(t *testing.T) {
	t.Parallel()
	store, _, routes := newRealShop(t, time.Now)
	var bearer []string // empty until the login
	send := func(want int, method, url, body string) *http.Response {
		t.Helper()
		resp := request(t, routes, method, url, body, bearer...)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d", method, url, resp.StatusCode, want)
		}
		return resp
	}

	send(201, "POST", "/register", karimJSON)
	send(409, "POST", "/register", strings.Replace(karimJSON, "karim@", "KARIM@", 1)) // the same address
	send(401, "POST", "/login", strings.Replace(karimJSON, "password\"}", "Password\"}", 1))
	login := decode[LoginResponse](t, send(200, "POST", "/login", karimJSON))
	bearer = []string{"Authorization", "Bearer " + login.Token}

	resp := send(201, "POST", "/orders", orderJSON)
	placed := decode[shop.Order](t, resp)
	if placed.Total != 1700 {
		t.Errorf("total = %d, want 1700", placed.Total)
	}
	pgtest.CheckStock(t, store, "MOU-1", 8)
	if list := decode[Page[shop.Order]](t, send(200, "GET", "/orders", "")); list.Total != 1 || list.Items[0].ID != placed.ID {
		t.Errorf("orders = %+v, want only %s", list, placed.ID)
	}
	send(200, "POST", resp.Header.Get("Location")+"/cancel", "")
	send(409, "POST", resp.Header.Get("Location")+"/cancel", "")
	pgtest.CheckStock(t, store, "MOU-1", 10)

	send(204, "POST", "/logout", "")
	send(401, "GET", "/me", "") // the old token is worthless now
}

func TestSessionExpires(t *testing.T) {
	t.Parallel()
	now := time.Now()
	_, users, routes := newRealShop(t, func() time.Time { return now })
	if _, err := users.Register(t.Context(), "karim@example.com", "karim's password", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	token, _, err := users.Login(t.Context(), "karim@example.com", "karim's password")
	if err != nil {
		t.Fatal(err)
	}
	me := func() *http.Response { return request(t, routes, "GET", "/me", "", "Authorization", "Bearer "+token) }
	if resp := me(); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	now = now.Add(24*time.Hour + time.Second)
	checkError(t, me(), 401, "invalid_token")
}

// Whatever a stranger types, it's never OUR error.
func TestStrangeText(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t, pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10))
	ts := newShop()
	ts.store, ts.Server.orders = store, store
	// UserByToken stays fake, and the other methods are the real ones.
	users, err := auth.New(store, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ts.auth.AuthService = users
	tests := []struct{ name, method, url, body, key string }{
		{"product URL", "GET", "/products/a%00b", "", ""},
		{"product URL, not UTF-8", "GET", "/products/a%FFb", "", ""},
		{"search", "GET", "/products?search=%00", "", ""},
		{"category", "GET", "/products?category=%FF", "", ""},
		{"order URL", "GET", "/orders/%00", "", ""},
		{"order line", "POST", "/orders", `{"items":[{"productId":"a\u0000b","quantity":1}]}`, ""},
		{"key", "POST", "/orders", orderJSON, "k\xff"},
		{"login", "POST", "/login", `{"email":"a\u0000b","password":"x"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := ts.as(t, "rahim", tt.method, tt.url, tt.body, "Idempotency-Key", tt.key)
			checkError(t, resp, 400, "invalid_text")
		})
	}
}

func TestReadyWithDatabase(t *testing.T) {
	t.Parallel()
	pool := pgtest.DB(t)
	server := &Server{ping: pool.PingContext}
	server.ready.Store(true)
	if resp := request(t, server.Routes(), "GET", "/ready", ""); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	checkError(t, request(t, server.Routes(), "GET", "/ready", ""), 503, "not_ready")
}

// Logs are read by many people, and kept for a long time.
func TestLogKeepsSecrets(t *testing.T) {
	t.Parallel()
	store, users, _ := newRealShop(t, time.Now)
	log := &bytes.Buffer{}
	server := New(Deps{
		Products: store, Orders: store, Auth: users, Ping: store.Ping, Now: time.Now,
		Logger: logging.New(log, "json", slog.LevelDebug), // everything we have
	})
	h := server.handler(Config{RequestTimeout: 10 * time.Second})

	request(t, h, "POST", "/register", karimJSON)
	request(t, h, "POST", "/login", strings.Replace(karimJSON, "karim's", "wrong", 1))
	token := decode[LoginResponse](t, request(t, h, "POST", "/login", karimJSON)).Token
	request(t, h, "GET", "/me", "", "Authorization", "Bearer "+token)
	if err := server.bg.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, "karim's password", "wrong password", "karim@example.com"} {
		if token == "" || strings.Contains(log.String(), secret) {
			t.Errorf("%q is in the log", secret)
		}
	}
	if n := strings.Count(log.String(), `"msg":"request"`); n != 4 {
		t.Errorf("%d requests in the log, want 4", n)
	}
}
