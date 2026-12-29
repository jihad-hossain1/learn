package main

import (
	"context"
	"errors"
	"time"
)

// What the handlers need from the database. They don't know that it's
// PostgreSQL, and there's no SQL and no sql.ErrNoRows in these interfaces.

type Store interface {
	List(ctx context.Context, f ProductFilter) (page []Product, total int, err error)
	Get(ctx context.Context, id string) (Product, error)
	Create(ctx context.Context, p Product) error
	Update(ctx context.Context, id string, change func(*Product) error) (Product, error)
	Delete(ctx context.Context, id string) error
}

type OrderStore interface {
	PlaceOrder(ctx context.Context, userID, key string, lines []OrderLine, now time.Time) (o Order, created bool, err error)
	Order(ctx context.Context, id string) (Order, error)
	Orders(ctx context.Context, userID string, offset, limit int) (page []Order, total int, err error)
	CancelOrder(ctx context.Context, id string) (Order, error)
	ShipOrder(ctx context.Context, id string) (Order, error)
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
