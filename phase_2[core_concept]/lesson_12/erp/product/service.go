package product

import "errors"

func CreateProduct(name string, price float64, stock int)(Product, error){
	if name == "" {
		return  Product{}, errors.New("product name is required")
	}

	if price <= 0 {
		return  Product{}, errors.New("price must be greater than zero")
	}

	if stock < 0 {
		return Product{}, errors.New("stock cannot be negative")
	}

	return  Product{
		ID: 1,
		Name: name,
		Price: price,
		Stock: stock,
	},nil 
}