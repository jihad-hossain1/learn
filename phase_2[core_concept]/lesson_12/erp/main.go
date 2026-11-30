package main

import (
	"erp/product"
	"fmt"
)

func main() {
	fmt.Println("<ERP>")
	item,err:=product.CreateProduct("Laptop",70000,10)

	if err != nil {
		fmt.Println("Error:",err)
		return
	}

	fmt.Println("Product created scs")
	fmt.Println("ID:",item.ID)
	fmt.Println("Name:",item.Name)
	fmt.Println("Price:",item.Price)
	fmt.Println("Stock:",item.Stock)
}
