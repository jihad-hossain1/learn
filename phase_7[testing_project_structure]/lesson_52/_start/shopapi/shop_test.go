//go:build integration

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/shop/shopapi/db"
)

// newRealShop is wired like main.go: real store, real login, no fakes.
func newRealShop(t *testing.T) (*PGStore, *Auth, http.Handler) {
	t.Helper()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	auth, err := NewAuth(db.New(store.pool), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	bg, _ := newBackground()
	server := &Server{store: store, orders: store, auth: auth, now: time.Now, bg: bg, ping: store.pool.PingContext}
	return store, auth, server.Routes()
}

const karimJSON = `{"email":"karim@example.com","password":"karim's password"}`

// One customer, from the registration to the logout.
func TestCustomerStory(t *testing.T) {
	t.Parallel()
	store, _, routes := newRealShop(t)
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
	placed := decode[Order](t, resp)
	if placed.Total != 1700 {
		t.Errorf("total = %d, want 1700", placed.Total)
	}
	checkStock(t, store, "MOU-1", 8)
	if list := decode[Page[Order]](t, send(200, "GET", "/orders", "")); list.Total != 1 || list.Items[0].ID != placed.ID {
		t.Errorf("orders = %+v, want only %s", list, placed.ID)
	}
	send(200, "POST", resp.Header.Get("Location")+"/cancel", "")
	send(409, "POST", resp.Header.Get("Location")+"/cancel", "")
	checkStock(t, store, "MOU-1", 10)

	send(204, "POST", "/logout", "")
	send(401, "GET", "/me", "") // the old token is worthless now
}

func TestSessionExpires(t *testing.T) {
	t.Parallel()
	_, auth, routes := newRealShop(t)
	if _, err := auth.Register(t.Context(), "karim@example.com", "karim's password", RoleUser); err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.Login(t.Context(), "karim@example.com", "karim's password")
	if err != nil {
		t.Fatal(err)
	}
	me := func() *http.Response { return request(t, routes, "GET", "/me", "", "Authorization", "Bearer "+token) }
	if resp := me(); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	auth.now = func() time.Time { return time.Now().Add(sessionLifetime + time.Second) }
	checkError(t, me(), 401, "invalid_token")
}

// Whatever a stranger types, it's never OUR error.
func TestStrangeText(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	shop := newShop()
	shop.Server.store, shop.Server.orders = store, store
	// UserByToken stays fake, and the other methods are the real ones.
	shop.auth.AuthService = &Auth{q: store.q, now: time.Now}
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
			resp := shop.as(t, "rahim", tt.method, tt.url, tt.body, "Idempotency-Key", tt.key)
			checkError(t, resp, 400, "invalid_text")
		})
	}
}

func TestReadyWithDatabase(t *testing.T) {
	t.Parallel()
	pool := newDB(t)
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

// A customer who gives up must not keep a lock.
func TestCancelledRequestLeavesNothing(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	ctx, cancel := context.WithCancel(t.Context())
	_, err := store.Update(ctx, "MOU-1", func(p *Product) error {
		p.Stock = 0
		cancel() // in the middle of the transaction
		return nil
	})
	if err == nil {
		t.Error("Update succeeded although its context was cancelled")
	}
	checkStock(t, store, "MOU-1", 10)
	if _, err := store.Update(t.Context(), "MOU-1", func(p *Product) error { p.Stock = 9; return nil }); err != nil {
		t.Errorf("the row is still locked: %v", err)
	}
}
