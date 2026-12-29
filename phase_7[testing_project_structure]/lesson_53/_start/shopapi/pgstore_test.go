//go:build integration

package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"example.com/shop/shopapi/db"
)

// newStore returns a store with the user U-1 and these products.
func newStore(t testing.TB, products ...Product) *PGStore {
	t.Helper()
	store := NewPGStore(newDB(t))
	err := store.q.CreateUser(t.Context(), db.CreateUserParams{
		ID: "U-1", Email: "rahim@example.com", Role: RoleUser, PasswordHash: []byte("x"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range products {
		if err := store.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func product(id, name, category string, price, stock int) Product {
	return Product{ID: id, Name: name, Category: category, Price: price, Stock: stock, CreatedAt: testTime}
}

func checkStock(t *testing.T, store Store, id string, want int) {
	t.Helper()
	p, err := store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Stock != want {
		t.Errorf("stock of %s = %d, want %d", id, p.Stock, want)
	}
}

// warmUp opens all ten connections. Without it, one connection would do most
// of the work while the others are still connecting, and nothing would collide.
func warmUp(t *testing.T, store *PGStore) {
	t.Helper()
	for range 10 {
		conn, err := store.pool.Conn(t.Context())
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

func TestPGStore(t *testing.T) {
	t.Parallel()
	testStore(t, NewPGStore(newDB(t))) // the same promises as the fake
}

func TestListSQL(t *testing.T) {
	t.Parallel()
	store := newStore(t,
		product("LAP-1", "Laptop", "computers", 74500, 3),
		product("MOU-1", "Mouse", "accessories", 850, 10),
		product("MOU-2", "Gaming Mouse", "accessories", 2500, 5),
		product("CAB-1", "Cable 100% copper", "accessories", 850, 7),
	)
	tests := []struct {
		name   string
		filter ProductFilter
		want   []string
		total  int
	}{
		{"all, by id", ProductFilter{Limit: 20}, []string{"CAB-1", "LAP-1", "MOU-1", "MOU-2"}, 4},
		{"category", ProductFilter{Category: "computers", Limit: 20}, []string{"LAP-1"}, 1},
		{"search ignores case", ProductFilter{Search: "MOUSE", Limit: 20}, []string{"MOU-1", "MOU-2"}, 2},
		{"% is an ordinary character", ProductFilter{Search: "%", Limit: 20}, []string{"CAB-1"}, 1},
		{"the maximum is included", ProductFilter{MaxPrice: 850, Limit: 20}, []string{"CAB-1", "MOU-1"}, 2},
		{"cheap first, then by id", ProductFilter{Sort: "price", Limit: 20}, []string{"CAB-1", "MOU-1", "MOU-2", "LAP-1"}, 4},
		{"expensive first", ProductFilter{Sort: "price_desc", Limit: 20}, []string{"LAP-1", "MOU-2", "CAB-1", "MOU-1"}, 4},
		{"second page", ProductFilter{Offset: 3, Limit: 3}, []string{"MOU-2"}, 4},
		{"after the last page", ProductFilter{Offset: 30, Limit: 3}, nil, 4},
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
	store := newStore(t, product("LAP-1", "Laptop", "computers", 74500, 1))
	warmUp(t, store)
	var sold, tooLate atomic.Int64
	atOnce(50, func(int) {
		_, _, err := store.PlaceOrder(t.Context(), "U-1", "", []OrderLine{{"LAP-1", 1}}, testTime)
		var stockErr *StockError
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
	checkStock(t, store, "LAP-1", 0)
}

// A nervous customer clicks 20 times. The key is the same every time.
func TestSameKeyAtOnce(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 100))
	warmUp(t, store)
	var created atomic.Int64
	ids := make([]string, 20)
	atOnce(len(ids), func(i int) {
		o, isNew, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []OrderLine{{"MOU-1", 2}}, testTime)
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
	checkStock(t, store, "MOU-1", 98)

	_, _, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []OrderLine{{"MOU-1", 3}}, testTime)
	if !errors.Is(err, ErrKeyReused) {
		t.Errorf("another order with the same key: %v, want ErrKeyReused", err)
	}
}

// Half of the customers order A and B, the others B and A. Many orders,
// because it takes some luck to see a deadlock.
func TestNoDeadlock(t *testing.T) {
	t.Parallel()
	store := newStore(t,
		product("A", "Mouse", "accessories", 850, 1000),
		product("B", "Cable", "accessories", 200, 1000))
	warmUp(t, store)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	atOnce(500, func(i int) {
		lines := []OrderLine{{"A", 1}, {"B", 1}}
		if i%2 == 0 {
			slices.Reverse(lines)
		}
		_, _, err := store.PlaceOrder(ctx, "U-1", "", lines, testTime)
		if err != nil && ctx.Err() == nil {
			t.Error(err)
			cancel() // one error is enough: stop the others
		}
	})
	if !t.Failed() {
		checkStock(t, store, "A", 500)
		checkStock(t, store, "B", 500)
	}
}

func TestOrderAllOrNothing(t *testing.T) {
	t.Parallel()
	store := newStore(t,
		product("LAP-1", "Laptop", "computers", 74500, 1),
		product("MOU-1", "Mouse", "accessories", 850, 10))
	place := func(laptops int) (Order, error) {
		o, _, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []OrderLine{{"MOU-1", 2}, {"LAP-1", laptops}}, testTime)
		return o, err
	}

	var stockErr *StockError
	if _, err := place(5); !errors.As(err, &stockErr) {
		t.Fatalf("error = %v, want a StockError", err)
	}
	checkStock(t, store, "MOU-1", 10)
	if _, total, err := store.Orders(t.Context(), "U-1", 0, 20); err != nil || total != 0 {
		t.Errorf("%d orders, %v, want none", total, err)
	}

	// The key wasn't used up, either.
	o, err := place(1)
	if err != nil || o.Total != 2*850+74500 {
		t.Errorf("order = %+v, %v", o, err)
	}
	checkStock(t, store, "LAP-1", 0)
}

// The customer cancels while we ship. Only one of them may win.
func TestCancelOrShip(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	warmUp(t, store)
	for range 20 {
		o, _, err := store.PlaceOrder(t.Context(), "U-1", "", []OrderLine{{"MOU-1", 10}}, testTime)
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
			} else if !errors.Is(err, ErrOrderStatus) {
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
		checkStock(t, store, "MOU-1", want)
		if _, err := store.Update(t.Context(), "MOU-1", func(p *Product) error { p.Stock = 10; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrationsDownAndUp(t *testing.T) {
	t.Parallel()
	pool := newDB(t)
	migrator, err := newMigrator(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	testStore(t, NewPGStore(pool))
}
