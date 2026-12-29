package httpapi

import "example.com/shop/internal/shop"

// ProductRequest is what a client may send for POST and PUT.
type ProductRequest struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Price    int    `json:"price"`
	Stock    *int   `json:"stock"` // a pointer, to tell "missing" from 0
}

// PatchRequest changes only the fields that are present.
type PatchRequest struct {
	Name     *string `json:"name"`
	Category *string `json:"category"`
	Price    *int    `json:"price"`
	Stock    *int    `json:"stock"`
}

type OrderRequest struct {
	Items []shop.OrderLine `json:"items"`
}
