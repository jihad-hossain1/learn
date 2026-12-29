package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"example.com/shop/internal/shop"
)

// decode reads the JSON body of an answer.
func decode[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

const (
	laptopJSON = `{"id":"LAP-1","name":"Laptop","category":"computers","price":74500,"stock":3}`
	mouseJSON  = `{"name":"Mouse","category":"accessories","price":900,"stock":10}`
	orderJSON  = `{"items":[{"productId":"MOU-1","quantity":2}]}`
)

// TestAccess is the shop's list of who may do what. O-1 is Rahim's order.
func TestAccess(t *testing.T) {
	tests := []struct {
		route, body                 string
		nobody, rahim, karim, admin int
	}{
		{"GET /products", "", 200, 200, 200, 200},
		{"GET /products/MOU-1", "", 200, 200, 200, 200},
		{"POST /products", laptopJSON, 401, 403, 403, 201},
		{"PUT /products/MOU-1", mouseJSON, 401, 403, 403, 200},
		{"PATCH /products/MOU-1", `{"price":900}`, 401, 403, 403, 200},
		{"DELETE /products/MOU-1", "", 401, 403, 403, 204},
		{"GET /me", "", 401, 200, 200, 200},
		{"GET /orders", "", 401, 200, 200, 200},
		{"GET /orders/O-1", "", 401, 200, 404, 200},
		{"POST /orders/O-1/cancel", "", 401, 200, 404, 200},
		{"POST /orders/O-1/ship", "", 401, 403, 403, 200},
	}
	for _, tt := range tests {
		method, url, _ := strings.Cut(tt.route, " ")
		for user, want := range map[string]int{
			"": tt.nobody, "rahim": tt.rahim, "karim": tt.karim, "admin": tt.admin,
		} {
			t.Run(tt.route+" as "+user, func(t *testing.T) {
				resp := newShop().as(t, user, method, url, tt.body) // a new shop every time
				if resp.StatusCode != want {
					t.Errorf("status = %d, want %d", resp.StatusCode, want)
				}
			})
		}
	}
}

func TestOtherPeoplesOrders(t *testing.T) {
	ts := newShop()
	read := func(url string) string {
		body, err := io.ReadAll(ts.as(t, "karim", "GET", url, "").Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	// Karim must not even learn that O-1 exists.
	if rahims, missing := read("/orders/O-1"), read("/orders/O-999"); rahims != missing {
		t.Errorf("Karim can see a difference:\n%s%s", rahims, missing)
	}

	ts.as(t, "karim", "POST", "/orders/O-1/cancel", "")
	if len(ts.orders.cancelled) != 0 {
		t.Errorf("Karim cancelled %q", ts.orders.cancelled)
	}
}

func TestListOrdersOwner(t *testing.T) {
	for user, want := range map[string]string{"rahim": "U-1", "karim": "U-2", "admin": ""} {
		ts := newShop()
		ts.orders.owner = "nobody asked"
		ts.as(t, user, "GET", "/orders", "")
		if got := ts.orders.owner; got != want {
			t.Errorf("%s gets the orders of %q, want %q", user, got, want)
		}
	}
}

func TestCreateProduct(t *testing.T) {
	ts := newShop()
	resp := ts.as(t, "admin", "POST", "/products", laptopJSON)
	if got := resp.Header.Get("Location"); resp.StatusCode != 201 || got != "/products/LAP-1" {
		t.Errorf("got %d, Location %q", resp.StatusCode, got)
	}
	want := shop.Product{
		ID: "LAP-1", Name: "Laptop", Category: "computers",
		Price: 74500, Stock: 3, CreatedAt: testTime,
	}
	if got := decode[shop.Product](t, resp); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
	if got := ts.products.products["LAP-1"]; got != want {
		t.Errorf("saved = %+v, want %+v", got, want)
	}

	checkError(t, ts.as(t, "admin", "POST", "/products", laptopJSON), 409, "already_exists")
}

func TestInvalidPatchSavesNothing(t *testing.T) {
	ts := newShop()
	before := ts.products.products["MOU-1"]
	checkError(t, ts.as(t, "admin", "PATCH", "/products/MOU-1", `{"stock":5,"price":-1}`), 422, "invalid_fields")
	if got := ts.products.products["MOU-1"]; got != before {
		t.Errorf("saved = %+v, want %+v", got, before)
	}
}

func TestListProductsFilter(t *testing.T) {
	tests := []struct {
		url  string
		want shop.ProductFilter
	}{
		{"/products", shop.ProductFilter{Limit: 20}},
		{"/products?page=3&limit=5", shop.ProductFilter{Offset: 10, Limit: 5}},
		{"/products?category=phones&search=pro&max_price=50000&sort=price_desc",
			shop.ProductFilter{Category: "phones", Search: "pro", MaxPrice: 50000, Sort: "price_desc", Limit: 20}},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			ts := newShop()
			ts.as(t, "", "GET", tt.url, "")
			if got := ts.products.filter; got != tt.want {
				t.Errorf("filter = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestOrderConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the "email" takes a second
		ts := newShop()
		place := func(wantStatus int) shop.Order {
			resp := ts.as(t, "karim", "POST", "/orders", orderJSON, "Idempotency-Key", "k-1")
			if resp.StatusCode != wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, wantStatus)
			}
			return decode[shop.Order](t, resp)
		}
		first := place(201)
		again := place(200) // the same request once more
		if first.UserID != "U-2" || again.ID != first.ID {
			t.Errorf("got %+v and then %+v", first, again)
		}
		if err := ts.bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(ts.log.String(), "order confirmation"); n != 1 {
			t.Errorf("%d confirmations, want 1", n)
		}
	})
}

func TestDatabaseDown(t *testing.T) {
	errDown := errors.New("connection refused")
	for _, route := range []string{
		"GET /products", "GET /products/MOU-1", "DELETE /products/MOU-1",
		"GET /orders", "GET /orders/O-1", "POST /orders/O-1/ship",
	} {
		t.Run(route, func(t *testing.T) {
			ts := newShop()
			ts.products.err, ts.orders.err = errDown, errDown
			method, url, _ := strings.Cut(route, " ")
			checkError(t, ts.as(t, "admin", method, url, ""), 500, "internal")
		})
	}
	t.Run("no order, no email", func(t *testing.T) {
		ts := newShop()
		ts.orders.err = errDown
		checkError(t, ts.as(t, "karim", "POST", "/orders", orderJSON), 500, "internal")
		if err := ts.bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ts.log.Len() != 0 {
			t.Errorf("there was a job: %s", ts.log)
		}
	})
}

func TestSessions(t *testing.T) {
	ts := newShop()
	checkError(t, ts.as(t, "stranger", "GET", "/me", ""), 401, "invalid_token")

	// If we can't look, that's our problem. Don't log everybody out!
	ts.auth.err = errors.New("connection refused")
	checkError(t, ts.as(t, "rahim", "GET", "/me", ""), 500, "internal")
}

func TestReady(t *testing.T) {
	ts := newShop()
	checkError(t, ts.as(t, "", "GET", "/ready", ""), 503, "not_ready") // still starting

	ts.ready.Store(true)
	if resp := ts.as(t, "", "GET", "/ready", ""); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}

	ts.ping = func(context.Context) error { return errors.New("connection refused") }
	checkError(t, ts.as(t, "", "GET", "/ready", ""), 503, "not_ready")
}
