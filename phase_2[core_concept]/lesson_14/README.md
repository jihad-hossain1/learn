# **Phase 2 — Go Core Concepts**

## **Lesson 14: Working with JSON in Go (**`encoding/json`**)**

Phase 2

Lesson 14 of 18

Intermediate Beginner

JSON is one of the most important concepts in backend development. When building REST APIs, you'll frequently convert Go structs into JSON responses and JSON requests into Go structs.

Since you've worked with Express and NestJS, think of Go's `encoding/json` package as the equivalent of JavaScript's `JSON.stringify()` and `JSON.parse()`.

## **1. What is JSON?**

JSON stands for **JavaScript Object Notation**.

Example:

```
{
  "id": 101,
  "name": "Laptop",
  "price": 75000.50,
  "inStock": true
}
```

JSON supports these data types:

| JSON type | Go type                                    |
| --------- | ------------------------------------------ |
| String    | `string`                                   |
| Number    | `int`, `float64`, etc.                     |
| Boolean   | `bool`                                     |
| Array     | Slice or array                             |
| Object    | Struct or map                              |
| Null      | `nil` / pointer or nullable representation |

Go provides the `encoding/json` package to work with JSON.

```
import "encoding/json"
```

## **2. Struct to JSON — Marshaling**

**Marshaling** means converting a Go value into JSON.

JavaScript equivalent:

```
JSON.stringify(product)
```

Go example:

```

package main

import (
    "encoding/json"
    "fmt"
)

type Product struct {
    ID       int
    Name     string
    Price    float64
    InStock  bool
}

func main() {
    product := Product{
        ID:      101,
        Name:    "Laptop",
        Price:   75000.50,
        InStock: true,
    }

    jsonData, err := json.Marshal(product)
    if err != nil {
        fmt.Println("JSON error:", err)
        return
    }

    fmt.Println(string(jsonData))
}

```

**Output:**

```
{"ID":101,"Name":"Laptop","Price":75000.5,"InStock":true}
```

Notice that `json.Marshal()` returns two values:

```
jsonData, err := json.Marshal(product)
```

- `jsonData`: JSON bytes (`[]byte`)
- `err`: error, if conversion fails

We use `string(jsonData)` to display the JSON as a string.

## **3. JSON Struct Tags**

You probably don't want API responses with uppercase field names such as `ID` and `InStock`.

Go supports **struct tags** to customize JSON field names.

```
type Product struct {
    ID      int     `json:"id"`
    Name    string  `json:"name"`
    Price   float64 `json:"price"`
    InStock bool    `json:"inStock"`
}
```

Now the JSON output becomes:

```
{
  "id": 101,
  "name": "Laptop",
  "price": 75000.5,
  "inStock": true
}
```

### **Important JSON tags**

| Tag                      | Purpose                                                    |
| ------------------------ | ---------------------------------------------------------- |
| `json:"name"`            | Customize JSON field name                                  |
| `json:"-"`               | Exclude field from JSON                                    |
| `json:"email,omitempty"` | Omit zero-valued field                                     |
| `json:",omitempty"`      | Keep default field name, omit zero value                   |
| `json:"name,string"`     | Encode supported numeric or boolean values as JSON strings |

Example:

```
type User struct {
    ID       int    `json:"id"`
    Name     string `json:"name"`
    Password string `json:"-"`
    Email    string `json:"email,omitempty"`
}
```

When marshaled, `Password` will not appear in the JSON output.

**Important:** `omitempty` omits zero values, including `0`, `false`, `""`, nil pointers and empty slices/maps. It does not mean "omit only if the field is nil."

## **4. JSON to Struct — Unmarshaling**

**Unmarshaling** means converting JSON into a Go value.

JavaScript equivalent:

```
JSON.parse(jsonString)
```

Go example:

```

package main

import (
    "encoding/json"
    "fmt"
)

type Product struct {
    ID      int     `json:"id"`
    Name    string  `json:"name"`
    Price   float64 `json:"price"`
    InStock bool    `json:"inStock"`
}

func main() {
    jsonData := `{
        "id": 101,
        "name": "Laptop",
        "price": 75000.50,
        "inStock": true
    }`

    var product Product

    err := json.Unmarshal([]byte(jsonData), &product)
    if err != nil {
        fmt.Println("JSON error:", err)
        return
    }

    fmt.Println("ID:", product.ID)
    fmt.Println("Name:", product.Name)
    fmt.Println("Price:", product.Price)
    fmt.Println("In Stock:", product.InStock)
}

```

**Output:**

```
ID: 101
Name: Laptop
Price: 75000.5
In Stock: true
```

### **Why do we pass&#x20;**`&product`**?**

```
json.Unmarshal([]byte(jsonData), &product)
```

Because `Unmarshal()` needs a pointer to the destination value so it can populate the struct.

Remember your previous pointer lesson:

- `product` = actual struct value
- `&product` = memory address of that struct

## **5. JSON Arrays and Slices**

Real APIs usually return multiple records.

Example JSON:

```
[
  {
    "id": 1,
    "name": "Laptop",
    "price": 75000
  },
  {
    "id": 2,
    "name": "Keyboard",
    "price": 2500
  },
  {
    "id": 3,
    "name": "Mouse",
    "price": 800
  }
]
```

Go implementation:

```

package main

import (
    "encoding/json"
    "fmt"
)

type Product struct {
    ID    int     `json:"id"`
    Name  string  `json:"name"`
    Price float64 `json:"price"`
}

func main() {
    jsonData := `[
        {"id": 1, "name": "Laptop", "price": 75000},
        {"id": 2, "name": "Keyboard", "price": 2500},
        {"id": 3, "name": "Mouse", "price": 800}
    ]`

    var products []Product

    err := json.Unmarshal([]byte(jsonData), &products)
    if err != nil {
        fmt.Println(err)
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

```

Output:

```
ID: 1 | Name: Laptop | Price: 75000.00
ID: 2 | Name: Keyboard | Price: 2500.00
ID: 3 | Name: Mouse | Price: 800.00
```

**Remember:** JSON arrays generally map to Go slices when the length is not fixed.

## **6. Nested JSON Objects**

Consider an API response containing a customer and their address.

```
{
  "id": 101,
  "name": "Jihad",
  "address": {
    "city": "Dhaka",
    "country": "Bangladesh"
  }
}
```

Go structs:

```

package main

import (
    "encoding/json"
    "fmt"
)

type Address struct {
    City    string `json:"city"`
    Country string `json:"country"`
}

type Customer struct {
    ID      int     `json:"id"`
    Name    string  `json:"name"`
    Address Address `json:"address"`
}

func main() {
    jsonData := `{
        "id": 101,
        "name": "Jihad",
        "address": {
            "city": "Dhaka",
            "country": "Bangladesh"
        }
    }`

    var customer Customer

    err := json.Unmarshal([]byte(jsonData), &customer)
    if err != nil {
        fmt.Println(err)
        return
    }

    fmt.Println("Customer:", customer.Name)
    fmt.Println("City:", customer.Address.City)
    fmt.Println("Country:", customer.Address.Country)
}

```

Output:

```
Customer: Jihad
City: Dhaka
Country: Bangladesh
```

You can also use nested structs when generating JSON responses.

## **7. Using&#x20;**`map[string]any`**&#x20;for Dynamic JSON**

Sometimes you don't know the JSON structure in advance.

For example:

```
{
  "success": true,
  "message": "Product created",
  "data": {
    "id": 101,
    "name": "Laptop"
  }
}
```

You can decode this using a map.

```

package main

import (
    "encoding/json"
    "fmt"
)

func main() {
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

    data := response["data"].(map[string]any)

    fmt.Println("Product ID:", data["id"])
    fmt.Println("Product Name:", data["name"])
}

```

Output:

```
Success: true
Message: Product created
Product ID: 101
Product Name: Laptop
```

### **Important:&#x20;**`any`**&#x20;and type assertions**

`any` is an alias for `interface{}`.

When decoding arbitrary JSON into `any`:

| JSON value | Go decoded type  |
| ---------- | ---------------- |
| String     | `string`         |
| Number     | `float64`        |
| Boolean    | `bool`           |
| Object     | `map[string]any` |
| Array      | `[]any`          |
| Null       | `nil`            |

This code:

```
data := response["data"].(map[string]any)
```

is called a **type assertion**.

It assumes the value is a `map[string]any`. If the actual type is different, the program panics.

A safer approach:

```
data, ok := response["data"].(map[string]any)

if !ok {
    fmt.Println("Invalid data structure")
    return
}
```

For known API response structures, prefer structs over dynamic maps.

## **8. Pretty JSON Output**

For readable JSON during debugging, use `json.MarshalIndent()`.

```
jsonData, err := json.MarshalIndent(product, "", "  ")

if err != nil {
    fmt.Println(err)
    return
}

fmt.Println(string(jsonData))
```

Output:

```
{
  "id": 101,
  "name": "Laptop",
  "price": 75000,
  "inStock": true
}
```

Parameters:

```
json.MarshalIndent(value, prefix, indent)
```

- `value`: Go data to convert.
- `prefix`: Text added before each line.
- `indent`: Indentation characters.

## **9. Practical backend example — API response structure**

Let's create a reusable API response structure similar to what you might use in an Express or NestJS application.

```

package main

import (
    "encoding/json"
    "fmt"
)

type Product struct {
    ID    int     `json:"id"`
    Name  string  `json:"name"`
    Price float64 `json:"price"`
}

type APIResponse struct {
    Success bool   `json:"success"`
    Message string `json:"message"`
    Data    any    `json:"data,omitempty"`
}

func main() {
    product := Product{
        ID:    101,
        Name:  "Laptop",
        Price: 75000,
    }

    response := APIResponse{
        Success: true,
        Message: "Product created successfully",
        Data:    product,
    }

    jsonData, err := json.MarshalIndent(response, "", "  ")
    if err != nil {
        fmt.Println("Error:", err)
        return
    }

    fmt.Println(string(jsonData))
}

```

Output:

```
{
  "success": true,
  "message": "Product created successfully",
  "data": {
    "id": 101,
    "name": "Laptop",
    "price": 75000
  }
}
```

This is a useful pattern for building consistent API responses.

Later, when we study `net/http`, you'll use this pattern to return actual HTTP JSON responses.

## **10. JSON with files and HTTP**

Two important functions you'll encounter later:

| Function                           | Purpose                                |
| ---------------------------------- | -------------------------------------- |
| `json.NewEncoder(w).Encode(data)`  | Write JSON directly to an `io.Writer`  |
| `json.NewDecoder(r).Decode(&data)` | Read JSON directly from an `io.Reader` |

For example, in an HTTP handler:

```
func getProduct(w http.ResponseWriter, r *http.Request) {
    product := Product{
        ID:    101,
        Name:  "Laptop",
        Price: 75000,
    }

    w.Header().Set("Content-Type", "application/json")

    err := json.NewEncoder(w).Encode(product)
    if err != nil {
        http.Error(w, "JSON encoding failed", http.StatusInternalServerError)
        return
    }
}
```

This is an introduction. We'll cover proper HTTP status handling, request validation and API design in Phase 5.

## **11. Common mistakes**

| Mistake                                              | Correct approach                             |
| ---------------------------------------------------- | -------------------------------------------- |
| Passing a struct instead of a pointer to `Unmarshal` | Pass `&structValue`                          |
| Using lowercase struct fields                        | Use exported fields (uppercase first letter) |
| Forgetting JSON tags                                 | Define explicit JSON field names             |
| Ignoring JSON errors                                 | Always check `err`                           |
| Using unsafe type assertions                         | Use `value, ok := ...`                       |
| Assuming `float64` is exact for money                | Use integer minor units or decimal types     |
| Exposing password fields                             | Exclude sensitive fields with `json:"-"`     |

**Important:** `encoding/json` matches JSON object keys to exported Go struct fields. Unexported fields cannot be populated by the standard JSON decoder.

## **12. Practice exercises**

Try these without copying the examples.

### **Exercise 1 — Student JSON**

Create a `Student` struct with:

- `ID`
- `Name`
- `Age`
- `Email`
- `IsActive`

Requirements:

1. Create a student.
2. Convert the struct into JSON.
3. Print formatted JSON.
4. Exclude `Email` if it is empty.

Expected output:

```
{
  "id": 1,
  "name": "Rahim",
  "age": 22,
  "isActive": true
}
```

### **Exercise 2 — Product JSON decoding**

Given:

```
{
  "id": 101,
  "name": "Keyboard",
  "price": 2500,
  "quantity": 5
}
```

Requirements:

1. Create a `Product` struct.
2. Decode the JSON into the struct.
3. Calculate total price.
4. Print the product information.

Expected output:

```
Product: Keyboard
Price: 2500
Quantity: 5
Total: 12500
```

### **Exercise 3 — API response**

Create a reusable API response structure:

```
type APIResponse struct {
    Success bool   `json:"success"`
    Message string `json:"message"`
    Data    any    `json:"data,omitempty"`
}
```

Requirements:

1. Create a product.
2. Put it inside `APIResponse`.
3. Marshal the response.
4. Print formatted JSON.
5. Create another response with no data and check `omitempty`.

### **Exercise 4 — Nested JSON**

Create an `Order` struct containing:

- Order ID
- Customer information
- A slice of products
- Total amount

Convert the complete order into JSON.

## **Phase 2 progress**

**Go Core Concepts**

# **4/8**

- 11\. Strings and Runes
- 12\. Packages and Modules
- 13\. Go Standard Library
- 14\. Working with JSON
- 15\. File Handling
- 16\. Interfaces and Types
- 17\. Generics
- 18\. Defer, Panic and Recover

**Next lesson: Phase 2 — Lesson 15: File Handling in Go**

We'll learn how to create, read, write, append, delete and manage files and directories using `os`, `io` and `bufio` — including a practical JSON file-based product storage project.
