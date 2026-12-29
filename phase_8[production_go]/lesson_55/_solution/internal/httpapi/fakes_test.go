package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/shop"
)

// fakeAuth knows its users by their tokens.
type fakeAuth struct {
	AuthService // nil: a method that we didn't write panics
	users       map[string]auth.User
	err         error // if set, every call fails with it
}

func (f *fakeAuth) UserByToken(_ context.Context, token string) (auth.User, error) {
	if f.err != nil {
		return auth.User{}, f.err
	}
	u, ok := f.users[token]
	if !ok {
		return auth.User{}, auth.ErrNoSession
	}
	return u, nil
}

// fakeProducts is a Store in a map.
type fakeProducts struct {
	products map[string]shop.Product
	err      error
	filter   shop.ProductFilter // what List was last asked for
}

// List remembers the filter, but doesn't apply it: that's PostgreSQL's job.
func (f *fakeProducts) List(_ context.Context, filter shop.ProductFilter) ([]shop.Product, int, error) {
	f.filter = filter
	if f.err != nil {
		return nil, 0, f.err
	}
	all := []shop.Product{}
	for _, p := range f.products {
		all = append(all, p)
	}
	slices.SortFunc(all, func(a, b shop.Product) int { return strings.Compare(a.ID, b.ID) })
	return all, len(all), nil
}

func (f *fakeProducts) Get(_ context.Context, id string) (shop.Product, error) {
	if f.err != nil {
		return shop.Product{}, f.err
	}
	p, ok := f.products[id]
	if !ok {
		return shop.Product{}, shop.ErrNotFound
	}
	return p, nil
}

func (f *fakeProducts) Create(_ context.Context, p shop.Product) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.products[p.ID]; ok {
		return shop.ErrExists
	}
	f.products[p.ID] = p
	return nil
}

func (f *fakeProducts) Update(ctx context.Context, id string, change func(*shop.Product) error) (shop.Product, error) {
	p, err := f.Get(ctx, id) // a copy
	if err != nil {
		return shop.Product{}, err
	}
	if err := change(&p); err != nil {
		return shop.Product{}, err // nothing was saved
	}
	f.products[id] = p
	return p, nil
}

func (f *fakeProducts) Delete(ctx context.Context, id string) error {
	if _, err := f.Get(ctx, id); err != nil {
		return err
	}
	delete(f.products, id)
	return nil
}

// fakeOrders is an OrderStore in a map. It doesn't check stock or prices.
type fakeOrders struct {
	orders    map[string]shop.Order
	keys      map[string]string // user and idempotency key → order ID
	err       error
	owner     string   // what Orders was last asked for
	cancelled []string // the IDs that CancelOrder got
}

func (f *fakeOrders) PlaceOrder(_ context.Context, userID, key string, lines []shop.OrderLine, now time.Time) (shop.Order, bool, error) {
	if f.err != nil {
		return shop.Order{}, false, f.err
	}
	if id, ok := f.keys[userID+"/"+key]; ok && key != "" {
		return f.orders[id], false, nil
	}
	o := shop.Order{ID: fmt.Sprintf("O-%d", len(f.orders)+1), UserID: userID, Status: shop.StatusNew, CreatedAt: now}
	for _, line := range lines {
		o.Items = append(o.Items, shop.OrderItem{ProductID: line.ProductID, Quantity: line.Quantity})
	}
	f.orders[o.ID] = o
	f.keys[userID+"/"+key] = o.ID
	return o, true, nil
}

func (f *fakeOrders) Order(_ context.Context, id string) (shop.Order, error) {
	if f.err != nil {
		return shop.Order{}, f.err
	}
	o, ok := f.orders[id]
	if !ok {
		return shop.Order{}, shop.ErrOrderNotFound
	}
	return o, nil
}

func (f *fakeOrders) Orders(_ context.Context, userID string, _, _ int) ([]shop.Order, int, error) {
	f.owner = userID
	return []shop.Order{}, 0, f.err
}

func (f *fakeOrders) CancelOrder(ctx context.Context, id string) (shop.Order, error) {
	f.cancelled = append(f.cancelled, id)
	return f.setStatus(ctx, id, shop.StatusCancelled)
}

func (f *fakeOrders) ShipOrder(ctx context.Context, id string) (shop.Order, error) {
	return f.setStatus(ctx, id, shop.StatusShipped)
}

func (f *fakeOrders) setStatus(ctx context.Context, id string, status shop.OrderStatus) (shop.Order, error) {
	o, err := f.Order(ctx, id)
	if err != nil {
		return shop.Order{}, err
	}
	o.Status = status
	f.orders[id] = o
	return o, nil
}

// testShop is a whole shop without a database.
type testShop struct {
	*Server
	routes   http.Handler
	auth     *fakeAuth
	products *fakeProducts
	orders   *fakeOrders
	log      *bytes.Buffer // written by background jobs
}

var testTime = time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)

// newShop has three users, the product MOU-1, and Rahim's order O-1.
// Each user's token is simply their name.
func newShop() *testShop {
	bg, log := newBackground()
	ts := &testShop{
		log: log,
		auth: &fakeAuth{users: map[string]auth.User{
			"rahim": {ID: "U-1", Email: "rahim@example.com", Role: auth.RoleUser},
			"karim": {ID: "U-2", Email: "karim@example.com", Role: auth.RoleUser},
			"admin": {ID: "U-3", Email: "admin@example.com", Role: auth.RoleAdmin},
		}},
		products: &fakeProducts{products: map[string]shop.Product{
			"MOU-1": {ID: "MOU-1", Name: "Mouse", Category: "accessories", Price: 850, Stock: 10},
		}},
		orders: &fakeOrders{
			orders: map[string]shop.Order{"O-1": {ID: "O-1", UserID: "U-1", Status: shop.StatusNew}},
			keys:   map[string]string{},
		},
	}
	ts.Server = &Server{
		store: ts.products, orders: ts.orders, auth: ts.auth, bg: bg,
		now:  func() time.Time { return testTime },
		ping: func(context.Context) error { return nil },
	}
	ts.routes = ts.Routes()
	return ts
}

// as sends a request with the token of this user ("" means: not logged in).
func (ts *testShop) as(t testing.TB, user, method, url, body string, headers ...string) *http.Response {
	t.Helper()
	if user != "" {
		headers = append(headers, "Authorization", "Bearer "+user)
	}
	return request(t, ts.routes, method, url, body, headers...)
}
