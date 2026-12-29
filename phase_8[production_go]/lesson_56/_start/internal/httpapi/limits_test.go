//go:build integration

package httpapi

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"example.com/shop/internal/pgtest"
	"example.com/shop/internal/shop"
)

// What our rules allow must also fit into the database.
func TestLargestProduct(t *testing.T) {
	t.Parallel()
	want := pgtest.Product(strings.Repeat("A", 20), strings.Repeat("ক", 100), "computers", shop.MaxNumber, shop.MaxNumber)
	if err := want.Validate(); err != nil {
		t.Fatal(err)
	}
	store := pgtest.Store(t, want)
	if got, err := store.Get(t.Context(), want.ID); err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestLongestEmail(t *testing.T) {
	t.Parallel()
	_, _, routes := newRealShop(t, time.Now)
	var random strings.Builder // PostgreSQL would compress "aaaa..."
	for random.Len() < 10_000 {
		random.WriteString(rand.Text())
	}
	for length, want := range map[int]int{254: 201, 255: 422, 9000: 422} {
		const domain = "@example.com"
		email := random.String()[:length-len(domain)] + domain
		resp := request(t, routes, "POST", "/register", fmt.Sprintf(`{"email":%q,"password":"long enough"}`, email))
		if resp.StatusCode != want {
			t.Errorf("%d characters: status %d, want %d", length, resp.StatusCode, want)
		}
	}
}
