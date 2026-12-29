//go:build integration

package postgres_test // from outside: pgtest imports postgres

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"example.com/shop/internal/pgtest"
	"example.com/shop/internal/postgres"
	"example.com/shop/internal/shop"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// warmUp opens all ten connections. Without it, one connection would do most
// of the work while the others are still connecting, and nothing would collide.
func warmUp(t *testing.T, store *postgres.Store) {
	t.Helper()
	for range 10 {
		conn, err := store.Pool().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() // at the end of warmUp: back into the pool
	}
}

// atOnce runs fn n times at the same moment and waits for all of them.
func atOnce(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			fn(i)
		})
	}
	close(start)
	wg.Wait()
}

func TestListSQL(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t,
		pgtest.Product("LAP-1", "Laptop", "computers", 74500, 3),
		pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10),
		pgtest.Product("MOU-2", "Gaming Mouse", "accessories", 2500, 5),
		pgtest.Product("CAB-1", "Cable 100% copper", "accessories", 850, 7),
	)
	tests := []struct {
		name   string
		filter shop.ProductFilter
		want   []string
		total  int
	}{
		{"all, by id", shop.ProductFilter{Limit: 20}, []string{"CAB-1", "LAP-1", "MOU-1", "MOU-2"}, 4},
		{"category", shop.ProductFilter{Category: "computers", Limit: 20}, []string{"LAP-1"}, 1},
		{"search ignores case", shop.ProductFilter{Search: "MOUSE", Limit: 20}, []string{"MOU-1", "MOU-2"}, 2},
		{"% is an ordinary character", shop.ProductFilter{Search: "%", Limit: 20}, []string{"CAB-1"}, 1},
		{"the maximum is included", shop.ProductFilter{MaxPrice: 850, Limit: 20}, []string{"CAB-1", "MOU-1"}, 2},
		{"cheap first, then by id", shop.ProductFilter{Sort: "price", Limit: 20}, []string{"CAB-1", "MOU-1", "MOU-2", "LAP-1"}, 4},
		{"expensive first", shop.ProductFilter{Sort: "price_desc", Limit: 20}, []string{"LAP-1", "MOU-2", "CAB-1", "MOU-1"}, 4},
		{"second page", shop.ProductFilter{Offset: 3, Limit: 3}, []string{"MOU-2"}, 4},
		{"after the last page", shop.ProductFilter{Offset: 30, Limit: 3}, nil, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, total, err := store.List(t.Context(), tt.filter)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range page {
				got = append(got, p.ID)
			}
			if !slices.Equal(got, tt.want) || total != tt.total {
				t.Errorf("got %q of %d, want %q of %d", got, total, tt.want, tt.total)
			}
		})
	}
}

// 50 customers want the last laptop.
func TestLastLaptop(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t, pgtest.Product("LAP-1", "Laptop", "computers", 74500, 1))
	warmUp(t, store)
	var sold, tooLate atomic.Int64
	atOnce(50, func(int) {
		_, _, err := store.PlaceOrder(t.Context(), "U-1", "", []shop.OrderLine{{ProductID: "LAP-1", Quantity: 1}}, pgtest.Time)
		var stockErr *shop.StockError
		switch {
		case err == nil:
			sold.Add(1)
		case errors.As(err, &stockErr):
			tooLate.Add(1)
		default:
			t.Error(err)
		}
	})
	if sold.Load() != 1 || tooLate.Load() != 49 {
		t.Errorf("sold %d, too late %d, want 1 and 49", sold.Load(), tooLate.Load())
	}
	pgtest.CheckStock(t, store, "LAP-1", 0)
}

// A nervous customer clicks 20 times. The key is the same every time.
func TestSameKeyAtOnce(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t, pgtest.Product("MOU-1", "Mouse", "accessories", 850, 100))
	warmUp(t, store)
	var created atomic.Int64
	ids := make([]string, 20)
	atOnce(len(ids), func(i int) {
		o, isNew, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []shop.OrderLine{{ProductID: "MOU-1", Quantity: 2}}, pgtest.Time)
		if err != nil {
			t.Error(err)
		}
		if isNew {
			created.Add(1)
		}
		ids[i] = o.ID
	})
	if created.Load() != 1 || len(slices.Compact(ids)) != 1 {
		t.Errorf("%d orders created, IDs: %q, want one", created.Load(), ids)
	}
	pgtest.CheckStock(t, store, "MOU-1", 98)

	_, _, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []shop.OrderLine{{ProductID: "MOU-1", Quantity: 3}}, pgtest.Time)
	if !errors.Is(err, shop.ErrKeyReused) {
		t.Errorf("another order with the same key: %v, want ErrKeyReused", err)
	}
}

// Half of the customers order A and B, the others B and A. Many orders,
// because it takes some luck to see a deadlock.
func TestNoDeadlock(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t,
		pgtest.Product("A", "Mouse", "accessories", 850, 1000),
		pgtest.Product("B", "Cable", "accessories", 200, 1000))
	warmUp(t, store)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	atOnce(500, func(i int) {
		lines := []shop.OrderLine{{ProductID: "A", Quantity: 1}, {ProductID: "B", Quantity: 1}}
		if i%2 == 0 {
			slices.Reverse(lines)
		}
		_, _, err := store.PlaceOrder(ctx, "U-1", "", lines, pgtest.Time)
		if err != nil && ctx.Err() == nil {
			t.Error(err)
			cancel() // one error is enough: stop the others
		}
	})
	if !t.Failed() {
		pgtest.CheckStock(t, store, "A", 500)
		pgtest.CheckStock(t, store, "B", 500)
	}
}

func TestOrderAllOrNothing(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t,
		pgtest.Product("LAP-1", "Laptop", "computers", 74500, 1),
		pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10))
	place := func(laptops int) (shop.Order, error) {
		o, _, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []shop.OrderLine{{ProductID: "MOU-1", Quantity: 2}, {ProductID: "LAP-1", Quantity: laptops}}, pgtest.Time)
		return o, err
	}

	var stockErr *shop.StockError
	if _, err := place(5); !errors.As(err, &stockErr) {
		t.Fatalf("error = %v, want a StockError", err)
	}
	pgtest.CheckStock(t, store, "MOU-1", 10)
	if _, total, err := store.Orders(t.Context(), "U-1", 0, 20); err != nil || total != 0 {
		t.Errorf("%d orders, %v, want none", total, err)
	}

	// The key wasn't used up, either.
	o, err := place(1)
	if err != nil || o.Total != 2*850+74500 {
		t.Errorf("order = %+v, %v", o, err)
	}
	pgtest.CheckStock(t, store, "LAP-1", 0)
}

// The customer cancels while we ship. Only one of them may win.
func TestCancelOrShip(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t, pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10))
	warmUp(t, store)
	for range 20 {
		o, _, err := store.PlaceOrder(t.Context(), "U-1", "", []shop.OrderLine{{ProductID: "MOU-1", Quantity: 10}}, pgtest.Time)
		if err != nil {
			t.Fatal(err)
		}
		errs := make([]error, 4)
		atOnce(len(errs), func(i int) {
			if i == 0 {
				_, errs[i] = store.ShipOrder(t.Context(), o.ID)
			} else {
				_, errs[i] = store.CancelOrder(t.Context(), o.ID)
			}
		})
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !errors.Is(err, shop.ErrOrderStatus) {
				t.Error(err)
			}
		}
		if won != 1 {
			t.Errorf("%d of them succeeded, want 1", won)
		}
		want := 10 // cancelled: everything is back, exactly once
		if errs[0] == nil {
			want = 0 // shipped
		}
		pgtest.CheckStock(t, store, "MOU-1", want)
		if _, err := store.Update(t.Context(), "MOU-1", func(p *shop.Product) error { p.Stock = 10; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrationsDownAndUp(t *testing.T) {
	t.Parallel()
	pool := pgtest.DB(t)
	migrator, err := postgres.NewMigrator(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	mouse := pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10)
	if err := postgres.NewStore(pool).Create(t.Context(), mouse); err != nil {
		t.Error(err)
	}
}

// A customer who gives up must not keep a lock.
func TestCancelledRequestLeavesNothing(t *testing.T) {
	t.Parallel()
	store := pgtest.Store(t, pgtest.Product("MOU-1", "Mouse", "accessories", 850, 10))
	ctx, cancel := context.WithCancel(t.Context())
	_, err := store.Update(ctx, "MOU-1", func(p *shop.Product) error {
		p.Stock = 0
		cancel() // in the middle of the transaction
		return nil
	})
	if err == nil {
		t.Error("Update succeeded although its context was cancelled")
	}
	pgtest.CheckStock(t, store, "MOU-1", 10)
	if _, err := store.Update(t.Context(), "MOU-1", func(p *shop.Product) error { p.Stock = 9; return nil }); err != nil {
		t.Errorf("the row is still locked: %v", err)
	}
}
