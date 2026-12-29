package main

import (
	"context"
	"database/sql"
	"errors"

	"example.com/shop/shopapi/db"
)

// toProduct converts a row into our own type. The JSON depends on Product,
// not on the table, so a new column doesn't become public by accident.
func toProduct(p db.Product) Product {
	return Product{
		ID: p.ID, Name: p.Name, Category: p.Category,
		Price: p.Price, Stock: p.Stock,
		CreatedAt: p.CreatedAt.UTC(), // the driver uses the local time zone
	}
}

func productErr(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case isUniqueViolation(err):
		return ErrExists
	}
	return err
}

func (s *PGStore) List(ctx context.Context, f ProductFilter) ([]Product, int, error) {
	rows, err := s.q.ListProducts(ctx, db.ListProductsParams{
		Category: orNil(f.Category), MaxPrice: orNil(f.MaxPrice), Search: f.Search,
		Sort: f.Sort, MaxRows: f.Limit, Skip: f.Offset,
	})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountProducts(ctx, db.CountProductsParams{
		Category: orNil(f.Category), MaxPrice: orNil(f.MaxPrice), Search: f.Search,
	})
	if err != nil {
		return nil, 0, err
	}
	page := make([]Product, len(rows))
	for i, row := range rows {
		page[i] = toProduct(row)
	}
	return page, int(total), nil
}

func (s *PGStore) Get(ctx context.Context, id string) (Product, error) {
	p, err := s.q.GetProduct(ctx, id)
	return toProduct(p), productErr(err)
}

func (s *PGStore) Create(ctx context.Context, p Product) error {
	return productErr(s.q.CreateProduct(ctx, db.CreateProductParams{
		ID: p.ID, Name: p.Name, Category: p.Category,
		Price: p.Price, Stock: p.Stock, CreatedAt: p.CreatedAt,
	}))
}

// Update locks the row, lets change decide, and saves the result. If change
// returns an error, nothing is saved.
func (s *PGStore) Update(ctx context.Context, id string, change func(*Product) error) (Product, error) {
	var p Product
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
		return Product{}, err
	}
	return p, nil
}

func (s *PGStore) Delete(ctx context.Context, id string) error {
	n, err := s.q.DeleteProduct(ctx, id)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
