package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

type Product struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Price    int    `json:"price"`
}

// startAPI starts a small product API on your own machine, so the examples
// work offline. Lessons 35 and 36 explain how to write a server like this.
func startAPI() *httptest.Server {
	var mu sync.Mutex // every request runs in its own goroutine
	products := []Product{
		{"LAP-1", "Laptop", "computers", 74500},
		{"MON-1", "Monitor", "computers", 18500},
		{"MOU-1", "Mouse", "accessories", 850},
		{"A/B 1", "Odd ID", "accessories", 10},
	}
	flakyCalls := 0

	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, status int, msg string) {
		reply(w, status, map[string]string{"error": msg})
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /products", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		category := r.URL.Query().Get("category")
		found := []Product{}
		for _, p := range products {
			if category == "" || p.Category == category {
				found = append(found, p)
			}
		}
		reply(w, http.StatusOK, found)
	})

	mux.HandleFunc("GET /products/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range products {
			if p.ID == r.PathValue("id") {
				reply(w, http.StatusOK, p)
				return
			}
		}
		fail(w, http.StatusNotFound, "no such product")
	})

	mux.HandleFunc("POST /products", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			fail(w, http.StatusUnauthorized, "missing or wrong token")
			return
		}
		var p Product
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			fail(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if p.Price <= 0 {
			fail(w, http.StatusUnprocessableEntity, "price must be above 0")
			return
		}
		mu.Lock()
		defer mu.Unlock()
		products = append(products, p)
		reply(w, http.StatusCreated, p)
	})

	// Fails twice, then works: like a server that is restarting.
	mux.HandleFunc("GET /products/FLAKY", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		flakyCalls++
		if flakyCalls <= 2 {
			fail(w, http.StatusServiceUnavailable, "restarting")
			return
		}
		reply(w, http.StatusOK, Product{"FLAKY", "Finally", "test", 1})
	})

	mux.HandleFunc("GET /products/SLOW", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
			reply(w, http.StatusOK, Product{"SLOW", "Slow", "test", 1})
		case <-r.Context().Done():
		}
	})

	return httptest.NewServer(mux)
}
