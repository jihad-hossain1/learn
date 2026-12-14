package main

import (
	"encoding/json"
	"fmt"
	"net/http"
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

func prettyJSONOutput() {
	product := ProductTag{
		ID:      11,
		Name:    "Jackfruit",
		Price:   120.89,
		InStock: true,
	}

	jsonData, err := json.MarshalIndent(product, "", " ")
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println(string(jsonData))

}

type ProductFromApi struct {
	ID    int     `json:"id"`
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

type ApiResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func practicalApiResponse() {
	product := ProductFromApi{
		ID:    111,
		Name:  "Potato",
		Price: 20.99,
	}

	response := ApiResponse{
		Success: true,
		Message: "Product created successfully",
		Data:    product,
	}

	jsonData, err := json.MarshalIndent(response, "", " ")
	if err != nil {
		fmt.Println("Error:", err)
		return
	}

	fmt.Println(string(jsonData))
}

func getProduct(w http.ResponseWriter, r *http.Request) {
	product := ProductTag{
		ID:    203,
		Name:  "Laptop",
		Price: 75000.56,
	}

	w.Header().Set("Content-Type", "application/json")

	err := json.NewEncoder(w).Encode(product)
	if err != nil {
		http.Error(w, "JSON encoding failed", http.StatusInternalServerError)
		return
	}
}

func JSONwithFilesAndHTTP() {
	// getProduct()
}

type Student struct {
	ID int `json:"id"`
	Name string `json:"name"`
	Email string `json:"-"`
	IsActive bool `json:"isActive"`
}

func ex1(){
	student:= Student{
		ID: 101,
		Name: "ali hsn",
		Email: "ali@gmail.com",
		IsActive: true,
	}

	jsonData, err := json.Marshal(student)
	if err!= nil {
		fmt.Println("parse error:",err)
		return
	}

	fmt.Println(string(jsonData))
}

type ExProduct struct {
	ID int `json:"id"`
	Name string `json:"name"`
	Qty int `json:"quantity"`
	Price float64 `json:"price"`
}

func ex2(){
	jsonData := `{
  			"id": 101,
  			"name": "Keyboard",
  			"price": 2500.90903409534,
  			"quantity": 5
    }` 

	var response ExProduct

	err := json.Unmarshal([]byte(jsonData),&response )
	if err != nil {
		fmt.Println("JSON parse error:",err)
	}

	fmt.Println("Product Name:",response.Name)
	fmt.Printf("Product Price:%.2f\n",response.Price)

}

type ExApiRes struct {
	Success bool `json:"success"`
	Message string `json:"message"`
	Data any `json:"data,omitempty`
}

func ex3(){
	product := ExProduct{
		ID: 201,
		Name: "Mouse",
		Price: 1000.99,
		Qty: 2,
	}

	dataResponse := ExApiRes{
		Success: true,
		Message: "Data Retrive done",
		Data: product,
	}

	response,err := json.Marshal(dataResponse)
	if err != nil {
		fmt.Println("JSON got error:",err)
		return
	}

	fmt.Println(string(response))
}

type CustomerInfo struct {
	ID int `json:"id"`
	Name string `json:"name"`
	Address string `json:"address"`
}

type Order struct {
	ID int `json:"id"`
	CusInfo CustomerInfo `json:"cus_info"`
	Products []ExProduct `json:"products"`
	TotalAmount float64 `json:"total_amount"`
}

func ex4(){
	products := []ExProduct{
	{
		ID: 301,
		Name: "Laptop",
		Qty: 4,
		Price: 20000,
	},
	}

	var total_amount float64

	for _,val := range products{
		total_amount = val.Price * float64(val.Qty)
	}

	order := Order{
		ID: 233,
		CusInfo: CustomerInfo{
			ID: 101,
			Name: "Xyx Customer.",
			Address: "123 vip lane, dhaka, BD.",
		},
		Products: products,
		TotalAmount: total_amount,
	}

	jsonData,err := json.Marshal(order)
	if err != nil {
		fmt.Println("JSON parse error:",err)
		return
	}

	fmt.Println(string(jsonData))
}

func main() {
	fmt.Println("<Lesson 14>")
	// marshalJSON()
	// structTagJSON()
	// jsonToStruct()
	// arraySliceJSON()
	// dynamicJSON()
	// prettyJSONOutput()
	// practicalApiResponse()
	// JSONwithFilesAndHTTP()
	// ex1()
	// ex2()
	// ex3()
	ex4()
}
