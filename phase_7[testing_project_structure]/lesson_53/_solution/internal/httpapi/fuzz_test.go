//go:build integration

package httpapi

import (
	"encoding/json"
	"math"
	"net/url"
	"testing"

	"example.com/shop/internal/pgtest"
	"example.com/shop/internal/shop"
)

// newFuzzShop has fake users, and everything else is real.
func newFuzzShop(f *testing.F) *testShop {
	ts, store := newShop(), pgtest.Store(f)
	ts.Server.store, ts.Server.orders = store, store
	return ts
}

// Whatever a stranger looks for, it's never OUR error.
func FuzzSearch(f *testing.F) {
	ts := newFuzzShop(f)
	f.Add("mouse", "LAP-1")
	f.Fuzz(func(t *testing.T, search, id string) {
		for _, address := range []string{
			"/products?search=" + url.QueryEscape(search),
			"/products/" + url.PathEscape(id),
		} {
			if resp := ts.as(t, "", "GET", address, ""); resp.StatusCode >= 500 {
				t.Errorf("GET %s = %d", address, resp.StatusCode)
			}
		}
	})
}

// A product is either refused, or saved exactly as it was sent.
func FuzzCreateProduct(f *testing.F) {
	ts := newFuzzShop(f)
	f.Add("LAP-1", "Laptop", 74500, 3)
	f.Add("LAP-1", "Laptop", math.MaxInt, 3) // fuzzing rarely gets there by itself
	f.Add("LAP-1", "Laptop", 74500, math.MaxInt)
	f.Fuzz(func(t *testing.T, id, name string, price, stock int) {
		body, err := json.Marshal(ProductRequest{ID: id, Name: name, Category: "computers", Price: price, Stock: &stock})
		if err != nil {
			t.Fatal(err)
		}
		resp := ts.as(t, "admin", "POST", "/products", string(body))
		if resp.StatusCode == 422 {
			return
		}
		if resp.StatusCode != 201 {
			t.Fatalf("POST %s = %d", body, resp.StatusCode)
		}
		sent := decode[shop.Product](t, resp)
		location := resp.Header.Get("Location")
		if saved := decode[shop.Product](t, ts.as(t, "", "GET", location, "")); saved != sent {
			t.Errorf("sent %+v, saved %+v", sent, saved)
		}
		if resp := ts.as(t, "admin", "DELETE", location, ""); resp.StatusCode != 204 {
			t.Errorf("DELETE %s = %d", location, resp.StatusCode)
		}
	})
}
