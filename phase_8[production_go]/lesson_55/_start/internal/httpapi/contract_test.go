package httpapi

import (
	"errors"
	"testing"

	"example.com/shop/internal/shop"
)

// testStore checks what every Store promises. store must be empty.
func testStore(t *testing.T, store Store) {
	ctx := t.Context()
	mouse := shop.Product{ID: "MOU-1", Name: "Mouse", Category: "accessories", Price: 850, Stock: 10, CreatedAt: testTime}

	if _, err := store.Get(ctx, "MOU-1"); !errors.Is(err, shop.ErrNotFound) {
		t.Errorf("Get of a missing product: %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, "MOU-1"); !errors.Is(err, shop.ErrNotFound) {
		t.Errorf("Delete of a missing product: %v, want ErrNotFound", err)
	}
	if page, _, err := store.List(ctx, shop.ProductFilter{Limit: 20}); err != nil || page == nil {
		t.Errorf("List of an empty store: %#v, %v, want an empty slice that isn't nil", page, err)
	}

	if err := store.Create(ctx, mouse); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, mouse); !errors.Is(err, shop.ErrExists) {
		t.Errorf("second Create: %v, want ErrExists", err)
	}

	errNo := errors.New("no")
	_, err := store.Update(ctx, "MOU-1", func(p *shop.Product) error {
		p.Price = 1
		return errNo
	})
	if !errors.Is(err, errNo) {
		t.Errorf("Update: %v, want the error of the function", err)
	}
	got, err := store.Get(ctx, "MOU-1")
	if err != nil || got.Price != 850 || !got.CreatedAt.Equal(testTime) {
		t.Errorf("after a failed Update: %+v, %v, want %+v", got, err, mouse)
	}
}

func TestFakeProducts(t *testing.T) {
	testStore(t, &fakeProducts{products: map[string]shop.Product{}})
}
