//go:build integration

package main

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
)

// What our rules allow must also fit into the database.
func TestLargestProduct(t *testing.T) {
	t.Parallel()
	want := product(strings.Repeat("A", 20), strings.Repeat("ক", 100), "computers", maxNumber, maxNumber)
	if err := want.validate(); err != nil {
		t.Fatal(err)
	}
	store := newStore(t, want)
	if got, err := store.Get(t.Context(), want.ID); err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestLongestEmail(t *testing.T) {
	t.Parallel()
	_, _, routes := newRealShop(t)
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
