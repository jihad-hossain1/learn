// Package shop holds the products, the orders and their rules. It imports
// nothing but the standard library.
package shop

import (
	"errors"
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

// ProductFilter says which products to list. Zero values mean "don't care".
type ProductFilter struct {
	Category string
	Search   string
	MaxPrice int
	Sort     string // "", "price" or "price_desc"
	Offset   int
	Limit    int
}

var (
	ErrNotFound = errors.New("no such product")
	ErrExists   = errors.New("product already exists")
)

var (
	idPattern  = regexp.MustCompile(`^[A-Z0-9]+(-[A-Z0-9]+)*$`)
	categories = []string{"accessories", "computers", "phones"}
)

// MaxNumber is far above any real price, and fits into the integer columns.
const MaxNumber = 1_000_000_000

// Validate holds the business rules. They apply to every product, whether
// it was just created, replaced or patched.
func (p Product) Validate() error {
	bad := Problems{}
	bad.Check(p.ID != "", "id", "is required")
	bad.Check(idPattern.MatchString(p.ID), "id", "may only contain A-Z, 0-9 and single dashes")
	bad.Check(len(p.ID) <= 20, "id", "must be at most 20 characters")
	bad.Check(p.Name != "", "name", "is required")
	bad.Check(utf8.RuneCountInString(p.Name) <= 100, "name", "must be at most 100 characters")
	bad.Check(!strings.ContainsFunc(p.Name, unicode.IsControl), "name", "must not contain control characters")
	bad.Check(slices.Contains(categories, p.Category), "category",
		"must be one of: "+strings.Join(categories, ", "))
	bad.Check(p.Price > 0, "price", "must be above 0")
	bad.Check(p.Price <= MaxNumber, "price", "is too large")
	bad.Check(p.Stock >= 0, "stock", "must not be negative")
	bad.Check(p.Stock <= MaxNumber, "stock", "is too large")
	return bad.Err()
}
