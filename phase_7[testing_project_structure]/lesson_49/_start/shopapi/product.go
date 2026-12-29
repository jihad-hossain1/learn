package main

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Product is what we store and send.
type Product struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Category  string    `json:"category"`
	Price     int       `json:"price"` // whole taka
	Stock     int       `json:"stock"`
	CreatedAt time.Time `json:"createdAt"` // set by the server, never by a client
}

// ProductRequest is what a client may send for POST and PUT.
type ProductRequest struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Price    int    `json:"price"`
	Stock    *int   `json:"stock"` // a pointer, to tell "missing" from 0
}

// PatchRequest changes only the fields that are present.
type PatchRequest struct {
	Name     *string `json:"name"`
	Category *string `json:"category"`
	Price    *int    `json:"price"`
	Stock    *int    `json:"stock"`
}

var (
	idPattern  = regexp.MustCompile(`^[A-Z0-9]+(-[A-Z0-9]+)*$`)
	categories = []string{"accessories", "computers", "phones"}
)

// maxNumber is far above any real price, and fits into the integer columns.
const maxNumber = 1_000_000_000

// problems collects one message per field.
type problems map[string]string

func (p problems) check(ok bool, field, message string) {
	if _, exists := p[field]; !ok && !exists { // keep the first message
		p[field] = message
	}
}

func (p problems) err() error {
	if len(p) == 0 {
		return nil // a real nil, not an empty map
	}
	return invalid(p)
}

func invalid(fields map[string]string) *APIError {
	e := newError(http.StatusUnprocessableEntity, "invalid_fields", "some fields are not valid")
	e.Fields = fields
	return e
}

// validate holds the business rules. They apply to every product, whether
// it was just created, replaced or patched.
func (p Product) validate() error {
	bad := problems{}
	bad.check(p.ID != "", "id", "is required")
	bad.check(idPattern.MatchString(p.ID), "id", "may only contain A-Z, 0-9 and single dashes")
	bad.check(len(p.ID) <= 20, "id", "must be at most 20 characters")
	bad.check(p.Name != "", "name", "is required")
	bad.check(utf8.RuneCountInString(p.Name) <= 100, "name", "must be at most 100 characters")
	bad.check(!strings.ContainsFunc(p.Name, unicode.IsControl), "name", "must not contain control characters")
	bad.check(slices.Contains(categories, p.Category), "category",
		"must be one of: "+strings.Join(categories, ", "))
	bad.check(p.Price > 0, "price", "must be above 0")
	bad.check(p.Price <= maxNumber, "price", "is too large")
	bad.check(p.Stock >= 0, "stock", "must not be negative")
	bad.check(p.Stock <= maxNumber, "stock", "is too large")
	return bad.err()
}
