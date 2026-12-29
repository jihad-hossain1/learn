package postgres

import (
	"context"
	"database/sql"
	"errors"

	"example.com/shop/internal/postgres/db"
	"example.com/shop/internal/shop"
)

// toProduct converts a row into our own type. The JSON depends on Product,
// not on the table, so a new column doesn't become public by accident.
func toProduct(p db.Product) shop.Product {
	return shop.Product{
		ID: p.ID, Name: p.Name, Category: p.Category,
		Price: p.Price, Stock: p.Stock,
		CreatedAt: p.CreatedAt.UTC(), // the driver uses the local time zone
	}
}

func productErr(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return shop.ErrNotFound
	case isUniqueViolation(err):
		return shop.ErrExists
	}
	return clean(err)
}

func (s *Store) List(ctx context.Context, f shop.ProductFilter) ([]shop.Product, int, error) {
	rows, err := s.q.ListProducts(ctx, db.ListProductsParams{
		Category: orNil(f.Category), MaxPrice: orNil(f.MaxPrice), Search: f.Search,
		Sort: f.Sort, MaxRows: f.Limit, Skip: f.Offset,
	})
	if err != nil {
		return nil, 0, clean(err)
	}
	total, err := s.q.CountProducts(ctx, db.CountProductsParams{
		Category: orNil(f.Category), MaxPrice: orNil(f.MaxPrice), Search: f.Search,
	})
	if err != nil {
		return nil, 0, clean(err)
	}
	page := make([]shop.Product, len(rows))
	for i, row := range rows {
		page[i] = toProduct(row)
	}
	return page, int(total), nil
}

func (s *Store) Get(ctx context.Context, id string) (shop.Product, error) {
	p, err := s.q.GetProduct(ctx, id)
	return toProduct(p), productErr(err)
}

func (s *Store) Create(ctx context.Context, p shop.Product) error {
	return productErr(s.q.CreateProduct(ctx, db.CreateProductParams{
		ID: p.ID, Name: p.Name, Category: p.Category,
		Price: p.Price, Stock: p.Stock, CreatedAt: p.CreatedAt,
	}))
}

// Update locks the row, lets change decide, and saves the result. If change
// returns an error, nothing is saved.
func (s *Store) Update(ctx context.Context, id string, change func(*shop.Product) error) (shop.Product, error) {
	var p shop.Product
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.LockProduct(ctx, id)
		if err != nil {
			return productErr(err)
		}
		p = toProduct(row)
		if err := change(&p); err != nil {
			return err
		}
		return q.SaveProduct(ctx, db.SaveProductParams{
			ID: id, Name: p.Name, Category: p.Category, Price: p.Price, Stock: p.Stock,
		})
	})
	if err != nil {
		return shop.Product{}, err
	}
	return p, nil
}

func (s *Store) Delete(ctx context.Context, id string) error {
	n, err := s.q.DeleteProduct(ctx, id)
	if err == nil && n == 0 {
		return shop.ErrNotFound
	}
	return clean(err)
}
