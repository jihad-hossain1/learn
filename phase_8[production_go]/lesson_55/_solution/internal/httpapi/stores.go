package httpapi

import (
	"context"
	"time"

	"example.com/shop/internal/shop"
)

// What the handlers need from the database. They don't know that it's
// PostgreSQL, and there's no SQL and no sql.ErrNoRows in these interfaces.

type Store interface {
	List(ctx context.Context, f shop.ProductFilter) (page []shop.Product, total int, err error)
	Get(ctx context.Context, id string) (shop.Product, error)
	Create(ctx context.Context, p shop.Product) error
	Update(ctx context.Context, id string, change func(*shop.Product) error) (shop.Product, error)
	Delete(ctx context.Context, id string) error
}

type OrderStore interface {
	PlaceOrder(ctx context.Context, userID, key string, lines []shop.OrderLine, now time.Time) (o shop.Order, created bool, err error)
	Order(ctx context.Context, id string) (shop.Order, error)
	Orders(ctx context.Context, userID string, offset, limit int) (page []shop.Order, total int, err error)
	CancelOrder(ctx context.Context, id string) (shop.Order, error)
	ShipOrder(ctx context.Context, id string) (shop.Order, error)
}
