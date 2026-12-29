package main

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

type OrderStatus string

const (
	StatusNew       OrderStatus = "new"
	StatusShipped   OrderStatus = "shipped"
	StatusCancelled OrderStatus = "cancelled"
)

// Order keeps its own copy of names and prices. Changing or deleting a
// product later must not change an old order.
type Order struct {
	ID        string      `json:"id"`
	UserID    string      `json:"userId"`
	Status    OrderStatus `json:"status"`
	Items     []OrderItem `json:"items"` // never changed after the order is placed
	Total     int         `json:"total"`
	CreatedAt time.Time   `json:"createdAt"`
}

type OrderItem struct {
	ProductID string `json:"productId"`
	Name      string `json:"name"`
	Price     int    `json:"price"`
	Quantity  int    `json:"quantity"`
}

// OrderLine is what a customer wants. There is no price: we decide that.
type OrderLine struct {
	ProductID string `json:"productId"`
	Quantity  int    `json:"quantity"`
}

type OrderRequest struct {
	Items []OrderLine `json:"items"`
}

func (r OrderRequest) validate() error {
	bad := problems{}
	bad.check(len(r.Items) >= 1, "items", "must have at least one item")
	bad.check(len(r.Items) <= 20, "items", "must have at most 20 items")
	if len(bad) > 0 {
		return bad.err() // don't look at thousands of lines
	}
	for i, line := range r.Items {
		field := fmt.Sprintf("items[%d].", i)
		bad.check(line.ProductID != "", field+"productId", "is required")
		bad.check(line.Quantity >= 1 && line.Quantity <= 100, field+"quantity", "must be from 1 to 100")
		first := slices.IndexFunc(r.Items, func(l OrderLine) bool { return l.ProductID == line.ProductID })
		bad.check(first == i, field+"productId", "appears more than once")
	}
	return bad.err()
}

var (
	ErrOrderNotFound = errors.New("no such order")
	ErrOrderStatus   = errors.New("not possible in the order's current status")
	ErrKeyReused     = errors.New("idempotency key was used for a different order")
)

// UnknownProductError and StockError say which lines of an order are the
// problem: line number → message.
type UnknownProductError struct{ Lines map[int]string }

func (e *UnknownProductError) Error() string { return fmt.Sprintf("unknown products: %v", e.Lines) }

type StockError struct{ Lines map[int]string }

func (e *StockError) Error() string { return fmt.Sprintf("not enough stock: %v", e.Lines) }
