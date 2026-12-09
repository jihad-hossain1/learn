package main

import (
	"encoding/json"
	"fmt"
)

type Product struct {
	ID      int
	Name    string
	Price   float64
	InStock bool
}

func marshalJSON() {
	product := Product{
		ID:      101,
		Name:    "Laptop",
		Price:   56000.99,
		InStock: true,
	}

	jsonData, err := json.Marshal(product)
	if err != nil {
		fmt.Println("JSON error:", err)
		return
	}

	fmt.Println(string(jsonData))
}

type ProductTag struct {
	ID      int     `json:"id"`
	Name    string  `json:"name"`
	Price   float64 `json:"price"`
	InStock bool    `json:"inStock"`
}

func structTagJSON() {
	product := Product{
		ID:      101,
		Name:    "Laptop",
		Price:   56000.99,
		InStock: true,
	}

	jsonData, err := json.Marshal(product)
	if err != nil {
		fmt.Println("JSON error:", err)
		return
	}

	fmt.Println(string(jsonData))
}

func jsonToStruct() {
	jsonData := `{
	"id":101,
	"name":"Laptop",
	"price":56000.99,
	"inStock":true
	}`

	var product ProductTag

	err := json.Unmarshal([]byte(jsonData), &product)
	if err != nil {
		fmt.Println("JSON error:", err)
		return
	}

	fmt.Println("ID:", product.ID)
	fmt.Println("Name:", product.Name)
	fmt.Println("Price:", product.Price)
}

func arraySliceJSON() {
	jsonData := `[
        {"id": 1, "name": "Laptop", "price": 75000},
        {"id": 2, "name": "Keyboard", "price": 2500},
        {"id": 3, "name": "Mouse", "price": 800}
    ]`

	var products []ProductTag
	err := json.Unmarshal([]byte(jsonData), &products)
	if err != nil {
		fmt.Println("JSON error:", err)
		return
	}

	for _, product := range products {
		fmt.Printf(
			"ID: %d | Name: %s | Price: %.2f\n",
			product.ID,
			product.Name,
			product.Price,
		)
	}

}

func dynamicJSON() {
	jsonData := `{
		"success": true,
        "message": "Product created",
        "data": {
            "id": 101,
            "name": "Laptop"
        }
	}`

	var response map[string]any

	err := json.Unmarshal([]byte(jsonData), &response)
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println("Success:", response["success"])
	fmt.Println("Message:", response["message"])

	data, ok := response["data"].(map[string]any)
	if !ok {
		fmt.Println("Invalid data structure")
		return
	}

	fmt.Println("Product ID:", data["id"])
	fmt.Println("Product Name:", data["name"])
}



func main() {
	fmt.Println("<Lesson 14>")
	// marshalJSON()
	// structTagJSON()
	// jsonToStruct()
	// arraySliceJSON()
	dynamicJSON()
}
