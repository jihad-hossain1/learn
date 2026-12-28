# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 25: Generics**

Phase 3

Lesson 25 of 26 (Phase 3: 6 of 7)

Intermediate → Advanced

You've already **used** generic code many times: `slices.Sort`, `slices.Contains`, `slices.IndexFunc`, `maps.Keys`, `cmp.Compare`, `min`, `max` all work with any suitable type. This lesson teaches you to **write** it.

Generics (Go 1.18+) let you write one function or type that works for many types, **without** giving up type safety the way `any` does. You'll learn the syntax, how **constraints** control which types are allowed, how to build generic data structures, and, just as important, when **not** to use generics.

TypeScript comparison:

| TypeScript                                         | Go                                              |
| -------------------------------------------------- | ----------------------------------------------- |
| `function first<T>(items: T[]): T`                 | `func First[T any](items []T) T`                |
| `<T extends HasId>`                                | `[T HasID]` (a constraint)                      |
| `<T extends number \| string>`                     | `[T int \| string]` or `[T cmp.Ordered]`        |
| `class Stack<T> { push(v: T) {...} }`              | `type Stack[T any] struct{...}` + methods       |
| `Map<K, V>`                                        | `Cache[K comparable, V any]`                    |
| `interface Page<T> { items: T[] }`                 | `type Page[T any] struct { Items []T }`         |
| Method with its own type parameter `map<U>(...)`   | **Not allowed** on methods; use a function      |
| Types erased at runtime                            | Each type is checked at compile time           |

Go uses **square brackets** `[T any]`, because `<` and `>` already mean "less than" and "greater than".

### **What you'll learn**

- Why generics: the problem with copy-paste and with `any`
- Type parameters and type inference
- Constraints: `any`, `comparable`, unions, `~T`, `cmp.Ordered`, your own
- Generic helpers: `Map`, `Filter`, `Reduce`, `GroupBy`
- Generic types: `Stack[T]`, `Set[T]`, `Page[T]`
- The zero value `var zero T`
- Constraints with methods, and generics vs interfaces
- When you must write the type yourself: `DecodeJSON[Product](...)`
- The rules and compiler errors you'll meet
- When **not** to use generics

## **1. The problem**

Summing numbers. Without generics, you write one function per type:

```go
func SumInts(nums []int) int {
	total := 0
	for _, n := range nums {
		total += n
	}
	return total
}

func SumFloats(nums []float64) float64 { /* same code again */ }
func SumMoney(nums []Money) Money      { /* and again */ }
```

Or use `any` (Lesson 21), which accepts everything and checks nothing:

```go
func SumAny(nums []any) any { ... } // needs a type switch inside; a []string compiles fine and fails at runtime
```

Neither is good. Copy-paste means fixing every bug three times. `any` moves errors from compile time to runtime.

## **2. Type parameters**

```go
func Sum[T int | float64](nums []T) T {
	var total T
	for _, n := range nums {
		total += n
	}
	return total
}
```

- `[T int | float64]` declares a **type parameter** `T`. Think of it as a placeholder for a type
- `int | float64` is its **constraint**: `T` may only be `int` or `float64`
- Inside, `T` is used like a normal type: `[]T`, `var total T`, `return total`

Calling it:

```go
fmt.Println(Sum([]int{1, 2, 3}))         // 6
fmt.Println(Sum([]float64{1.5, 2.5}))    // 4
fmt.Println(Sum[float64]([]float64{1, 2})) // 3  ← type written explicitly
```

Usually Go **infers** `T` from the arguments: `[]int` means `T = int`. You can also write it explicitly: `Sum[float64](...)`.

The compiler checks each call. `Sum([]string{"a"})` doesn't compile: `string does not satisfy int | float64 (string missing in int | float64)`. And `+` is allowed inside because **every** type in `int | float64` supports `+`.

## **3. Constraints**

A **constraint** is an interface. For generics, an interface describes a **set of types**: the types allowed for `T`.

### **A. `any` and `comparable`**

| Constraint     | Allowed types                     | What you can do with `T` |
| -------------- | --------------------------------- | ------------------------ |
| `any`          | every type                        | assign, pass around, store; **no** `+`, `<`, `==` |
| `comparable`   | types that support `==` and `!=`  | `==`, `!=`, use as map key |

```go
func Contains[T comparable](items []T, target T) bool {
	for _, it := range items {
		if it == target { // needs comparable
			return true
		}
	}
	return false
}

fmt.Println(Contains([]string{"go", "rust"}, "go"), Contains([]int{1, 2}, 5)) // true false
```

Slices, maps and functions are **not** comparable (Lesson 18), so `Contains([][]int{...}, ...)` won't compile. That's the runtime panic from Lesson 21 Section 8, caught at compile time instead.

### **B. `cmp.Ordered` — types that support `<`**

```go
func Max[T cmp.Ordered](a, b T) T {
	if a > b {
		return a
	}
	return b
}

fmt.Println(Max(3, 7), Max("apple", "banana"), Max(2.5, 1.5)) // 7 banana 2.5
```

`cmp.Ordered` means all integer types, all float types, and `string`. It's what `slices.Sort` and `slices.Max` use. (The built-in `max` from Lesson 18 does the same job; this is just to show how it's built.)

### **C. Your own constraint: unions and `~`**

```go
type Number interface {
	~int | ~int32 | ~int64 | ~float32 | ~float64
}

func SumNum[T Number](nums []T) T {
	var total T
	for _, n := range nums {
		total += n
	}
	return total
}
```

The **`~`** (tilde) means "this type, **or any type whose underlying type is this**". Remember Lesson 16: `type Money int64` has underlying type `int64`. Because of `~int64`, `Money` is allowed:

```go
prices := []Money{150050, 2550}
fmt.Println(SumNum(prices)) // ৳1526.00  ← the result is still Money, so String() is used
```

Without the `~`, the compiler refuses, and even suggests the fix:

```
Money does not satisfy int64 | float64 (possibly missing ~ for int64 in int64 | float64)
```

**Rule:** in your own number constraints, almost always use `~`, so custom types like `Money`, `Celsius` and `UserID` work.

> A constraint with a union like `Number` can **only** be used as a constraint. `var x Number` fails with `cannot use type Number outside a type constraint: interface contains type constraints`. Ordinary interfaces with just methods (like `fmt.Stringer`) work in both places.

## **4. Generic helper functions**

The `slices` package covers sorting and searching, but not transforming. These four helpers are the ones you'll most often write yourself:

```go
// Map turns a []T into a []U by applying f to each item.
func Map[T, U any](items []T, f func(T) U) []U {
	out := make([]U, 0, len(items))
	for _, it := range items {
		out = append(out, f(it))
	}
	return out
}

// Filter keeps the items for which keep returns true.
func Filter[T any](items []T, keep func(T) bool) []T {
	var out []T
	for _, it := range items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

// Reduce combines all items into one value.
func Reduce[T, A any](items []T, initial A, f func(A, T) A) A {
	acc := initial
	for _, it := range items {
		acc = f(acc, it)
	}
	return acc
}

// GroupBy puts items into groups by a key (Lesson 18's pattern, for any type).
func GroupBy[T any, K comparable](items []T, key func(T) K) map[K][]T {
	groups := make(map[K][]T)
	for _, it := range items {
		k := key(it)
		groups[k] = append(groups[k], it)
	}
	return groups
}
```

`Map[T, U any]` has **two** type parameters: the input item type and the output item type. `[T, U any]` is short for `[T any, U any]`.

```go
type Product struct {
	Name     string
	Category string
	Price    Money
}

products := []Product{
	{"Laptop", "electronics", 7500000},
	{"Mouse", "electronics", 80000},
	{"Desk", "furniture", 1200000},
}

names := Map(products, func(p Product) string { return p.Name })
fmt.Println(names) // [Laptop Mouse Desk]   (T = Product, U = string)

lengths := Map(names, func(s string) int { return len(s) })
fmt.Println(lengths) // [6 5 4]             (T = string, U = int)

cheap := Filter(products, func(p Product) bool { return p.Price < 2000000 })
fmt.Println(len(cheap), cheap[0].Name) // 2 Mouse

total := Reduce(products, Money(0), func(acc Money, p Product) Money { return acc + p.Price })
fmt.Println(total) // ৳87800.00

groups := GroupBy(products, func(p Product) string { return p.Category })
fmt.Println(len(groups["electronics"]), len(groups["furniture"])) // 2 1
```

This is Lesson 17's functions-as-values working together with generics. Compare with Lesson 17's `filterProducts`: that worked only for `[]Product`. `Filter` works for any slice.

## **5. Generic types**

Types can have type parameters too.

### **A. `Stack[T]`**

```go
type Stack[T any] struct {
	items []T
}

func (s *Stack[T]) Push(v T) {
	s.items = append(s.items, v)
}

func (s *Stack[T]) Pop() (T, bool) {
	var zero T // the zero value of whatever T is
	if len(s.items) == 0 {
		return zero, false
	}
	last := s.items[len(s.items)-1]
	s.items = s.items[:len(s.items)-1]
	return last, true
}

func (s *Stack[T]) Len() int { return len(s.items) }
```

```go
var s Stack[string] // T = string; the zero value is ready to use
s.Push("a")
s.Push("b")
v, ok := s.Pop()
fmt.Println(v, ok, s.Len()) // b true 1

s.Pop()
v, ok = s.Pop()             // empty now
fmt.Printf("%q %v\n", v, ok) // "" false

nums := &Stack[int]{}
nums.Push(42)
fmt.Println(nums.Pop()) // 42 true
```

Points to notice:

- When using a generic **type**, you write the type argument: `Stack[string]`, `Stack[int]`. Go can't infer it from nothing
- Methods repeat the type parameter in the receiver: `func (s *Stack[T]) Push(v T)`
- **`var zero T`** is how you get "nothing" for an unknown type: `0`, `""`, `nil`, or an empty struct. You can't write `return nil, false`, because `nil` isn't valid for every `T` (an `int`, for example)
- `Stack[string]` and `Stack[int]` are **different types**. `%T` prints `main.Stack[string]`

### **B. `Set[T]` — Lesson 18's set, for any type**

In Lesson 18 you wrote set helpers only for strings. Now:

```go
type Set[T comparable] struct {
	m map[T]struct{}
}

func NewSet[T comparable](items ...T) Set[T] {
	s := Set[T]{m: make(map[T]struct{}, len(items))}
	for _, it := range items {
		s.Add(it)
	}
	return s
}

func (s Set[T]) Add(v T)      { s.m[v] = struct{}{} }
func (s Set[T]) Has(v T) bool { _, ok := s.m[v]; return ok }
func (s Set[T]) Len() int     { return len(s.m) }

func (s Set[T]) Intersect(o Set[T]) Set[T] {
	out := NewSet[T]()
	for v := range s.m {
		if o.Has(v) {
			out.Add(v)
		}
	}
	return out
}
```

```go
a := NewSet("go", "sql", "docker")   // T inferred: string
b := NewSet("go", "rust", "docker")
fmt.Println(SortedItems(a.Intersect(b))) // [docker go]

ids := NewSet(3, 1, 2, 3)            // T inferred: int
fmt.Println(ids.Len(), ids.Has(2))   // 3 true
```

The constraint is `comparable` because map keys need `==`. `NewSet[T]()` with no arguments needs the explicit `[T]`: there's nothing to infer it from.

Value receivers work here because a map is a reference (Lesson 18): `Add` changes the shared map, not a copy.

### **C. Methods cannot have their own type parameters**

```go
func (s *Stack[T]) Map[U any](f func(T) U) []U { ... }
```

```
syntax error: method must have no type parameters
```

A method can use its type's parameters (`T`), but can't add new ones (`U`). Write a plain function instead: `func MapStack[T, U any](s *Stack[T], f func(T) U) []U`. That's why `Map`, `Filter` and the `slices` package are functions, not methods.

To print a set's items sorted, `SortedItems` needs `cmp.Ordered`, a **stricter** constraint than `Set`'s `comparable`. So it's also a function:

```go
func SortedItems[T cmp.Ordered](s Set[T]) []T {
	out := make([]T, 0, len(s.m))
	for v := range s.m {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}
```

## **6. Generic structs for API responses**

Every list endpoint in an API returns the same shape. One generic type covers them all:

```go
type Page[T any] struct {
	Items []T `json:"items"`
	Page  int `json:"page"`
	Total int `json:"total"`
}

page := Page[string]{Items: names[:2], Page: 1, Total: 3}
js, _ := json.Marshal(page)
fmt.Println(string(js)) // {"items":["Laptop","Mouse"],"page":1,"total":3}
fmt.Printf("%T\n", page) // main.Page[string]
```

`Page[ProductDTO]`, `Page[Customer]`, `Page[Order]`: same code, each fully typed. Other common ones are `Result[T]` and `Pair[K, V]`:

```go
type Pair[K comparable, V any] struct {
	Key   K
	Value V
}

pairs := []Pair[string, int]{{"a", 1}, {"b", 2}}
```

## **7. When you must write the type: `DecodeJSON[T]`**

Go infers type parameters from **arguments**. If `T` only appears in the **result**, there's nothing to infer from:

```go
func DecodeJSON[T any](data []byte) (T, error) {
	var v T
	err := json.Unmarshal(data, &v)
	return v, err
}

DecodeJSON([]byte("{}"))
// in call to DecodeJSON, cannot infer T
```

Write it explicitly:

```go
p, err := DecodeJSON[Product]([]byte(`{"Name":"Pen","Category":"stationery","Price":2000}`))
fmt.Println(p.Name, p.Price, err) // Pen ৳20.00 <nil>

m, err := DecodeJSON[map[string]int]([]byte(`{"a":1}`))
fmt.Println(m, err) // map[a:1] <nil>
```

This turns the two-step "declare a variable, then pass `&v`" pattern from Lesson 14 into one typed call. You'll use exactly this in Phase 5 to decode request bodies.

## **8. Generics vs interfaces**

Both let one function work with many types. When do you use which?

A constraint can also require **methods**:

```go
func JoinStringers[T fmt.Stringer](items []T, sep string) string {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.String()
	}
	return strings.Join(parts, sep)
}

fmt.Println(JoinStringers(prices, " + ")) // ৳1500.50 + ৳25.50
```

Compare with a plain interface parameter:

```go
func JoinIface(items []fmt.Stringer, sep string) string { ... same body ... }

JoinIface(prices, " + ")
// cannot use []Money{…} (value of type []Money) as []fmt.Stringer value in argument to JoinIface
```

A `[]Money` is **not** a `[]fmt.Stringer`, even though every `Money` is a `fmt.Stringer`. Their memory layouts differ, so Go won't convert a whole slice. You'd have to build a new `[]fmt.Stringer` by hand in a loop. The generic version accepts `[]Money` directly.

| Use an **interface** when...                                 | Use **generics** when...                                  |
| ------------------------------------------------------------ | --------------------------------------------------------- |
| You only call **methods** on the value                       | You need operators (`+`, `<`, `==`) on the values          |
| Different types are **mixed** in one collection (`[]Shape` with rectangles **and** circles, Lesson 20) | One collection holds **one** type, and you want that exact type back out (`Stack[int].Pop()` returns `int`, not `any`) |
| Behaviour varies per implementation (`PaymentMethod`, `Notifier`) | The **algorithm** is identical for every type (`Map`, `Filter`, `Set`, `Page`) |
| e.g. `io.Writer`, `error`, `http.Handler`                    | e.g. `slices.Sort`, `maps.Keys`, `sync.Map`-like containers, `Page[T]` |

Short version: **interfaces abstract behaviour; generics abstract types in data structures and algorithms.**

## **9. When NOT to use generics**

Generics are the newest Go feature, and the most over-used. Go's own advice: **start with concrete code, and add a type parameter only when you have actually written the same code for two or three types.**

Don't use generics when:

- **There's only one type.** `func Process[T Order](o T)` is just a harder way to write `func Process(o Order)`
- **An interface does the job.** If you only call methods, `func Save(w io.Writer)` is simpler than `func Save[W io.Writer](w W)`
- **It makes the code hard to read.** Three type parameters with nested constraints in business logic is usually a sign to step back
- **The standard library already has it.** Check `slices`, `maps`, `cmp` first (Lesson 18)

Good uses: data structures (sets, stacks, caches, queues), slice/map helpers, and shared shapes like `Page[T]` or `Repo[ID, T]`.

## **10. Rules and compiler errors**

| Code                                                       | Error |
| ---------------------------------------------------------- | ----- |
| `func Add[T any](a, b T) T { return a + b }`               | `invalid operation: operator + not defined on a (variable of type T constrained by any)` |
| `func Equal[T any](a, b T) bool { return a == b }`         | `invalid operation: a == b (incomparable types in type set)` |
| `Sum[T int64 \| float64]` called with `[]Money`            | `Money does not satisfy int64 \| float64 (possibly missing ~ for int64 in int64 \| float64)` |
| `func (s *Stack[T]) Map[U any](...)`                       | `syntax error: method must have no type parameters` |
| `DecodeJSON([]byte("{}"))`                                 | `in call to DecodeJSON, cannot infer T` |
| `JoinIface([]Money{...})` with `[]fmt.Stringer` parameter  | `cannot use []Money{…} (value of type []Money) as []fmt.Stringer value` |

How to fix each:

- `+` → use a numeric constraint (`Number`, `cmp.Ordered`)
- `==` → use `comparable`
- missing `~` → add `~` in your constraint
- method type parameter → make it a function
- cannot infer → write the type: `DecodeJSON[Product](...)`
- slice of interface → make the function generic (Section 8)

The rule behind all of them: **you can only do with `T` what every type in its constraint allows.**

## **11. Practical project — A generic repository**

A shop has products (string IDs like `"LAP-1"`), customers (int IDs) and orders (int IDs). Instead of writing three almost identical stores, write **one** generic `Repo[ID, T]` and a few generic helpers, then use them for an API-style page of products and some reports.

```go
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// =====================================================================
// Generic building blocks: written once, used for every type below
// =====================================================================

var ErrNotFound = errors.New("not found")

// Repo is an in-memory store for any type T, keyed by any ordered ID type.
type Repo[ID cmp.Ordered, T any] struct {
	name  string
	items map[ID]T
	idOf  func(T) ID // how to get the ID out of an item
}

func NewRepo[ID cmp.Ordered, T any](name string, idOf func(T) ID) *Repo[ID, T] {
	return &Repo[ID, T]{name: name, items: make(map[ID]T), idOf: idOf}
}

func (r *Repo[ID, T]) Save(items ...T) {
	for _, item := range items {
		r.items[r.idOf(item)] = item
	}
}

func (r *Repo[ID, T]) Get(id ID) (T, error) {
	item, ok := r.items[id]
	if !ok {
		var zero T
		return zero, fmt.Errorf("%s %v: %w", r.name, id, ErrNotFound)
	}
	return item, nil
}

// All returns every item, sorted by ID, so the order is stable.
func (r *Repo[ID, T]) All() []T {
	out := make([]T, 0, len(r.items))
	for _, id := range slices.Sorted(maps.Keys(r.items)) {
		out = append(out, r.items[id])
	}
	return out
}

func (r *Repo[ID, T]) Find(keep func(T) bool) []T {
	return Filter(r.All(), keep)
}

// Page is one page of results in an API response, for any item type.
type Page[T any] struct {
	Items   []T `json:"items"`
	Page    int `json:"page"`
	PerPage int `json:"perPage"`
	Total   int `json:"total"`
	Pages   int `json:"pages"`
}

func Paginate[T any](items []T, page, perPage int) Page[T] {
	total := len(items)
	pages := (total + perPage - 1) / perPage // round up
	start := min((page-1)*perPage, total)
	end := min(start+perPage, total)
	return Page[T]{
		Items:   slices.Clone(items[start:end]), // a copy, never nil (Lesson 18)
		Page:    page,
		PerPage: perPage,
		Total:   total,
		Pages:   pages,
	}
}

func Map[T, U any](items []T, f func(T) U) []U {
	out := make([]U, 0, len(items))
	for _, it := range items {
		out = append(out, f(it))
	}
	return out
}

func Filter[T any](items []T, keep func(T) bool) []T {
	out := []T{}
	for _, it := range items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

type Number interface {
	~int | ~int64 | ~float64
}

// SumBy adds up one numeric field of every item. N can be Money, thanks to ~int64.
func SumBy[T any, N Number](items []T, f func(T) N) N {
	var total N
	for _, it := range items {
		total += f(it)
	}
	return total
}

func GroupBy[T any, K comparable](items []T, key func(T) K) map[K][]T {
	groups := make(map[K][]T)
	for _, it := range items {
		groups[key(it)] = append(groups[key(it)], it)
	}
	return groups
}

// =====================================================================
// Domain types: three unrelated types, two different ID types
// =====================================================================

type Money int64 // paisa

func (m Money) String() string { return fmt.Sprintf("৳%d.%02d", m/100, m%100) }

type Product struct {
	SKU   string
	Name  string
	Price Money
}

type Customer struct {
	ID   int
	Name string
	City string
}

type Order struct {
	ID         int
	CustomerID int
	SKU        string
	Qty        int
	Total      Money
}

// ProductDTO is what the API sends: prices as text, JSON field names.
type ProductDTO struct {
	SKU   string `json:"sku"`
	Name  string `json:"name"`
	Price string `json:"price"`
}

func main() {
	products := NewRepo("product", func(p Product) string { return p.SKU })
	customers := NewRepo("customer", func(c Customer) int { return c.ID })
	orders := NewRepo("order", func(o Order) int { return o.ID })

	products.Save(
		Product{"LAP-1", "Laptop", 7500000},
		Product{"MOU-1", "Mouse", 80000},
		Product{"KEY-1", "Keyboard", 250000},
		Product{"MON-1", "Monitor", 1800000},
		Product{"DSK-1", "Desk", 1200000},
	)
	customers.Save(
		Customer{1, "Rahim", "Dhaka"},
		Customer{2, "Nadia", "Chattogram"},
		Customer{3, "Karim", "Dhaka"},
	)
	orders.Save(
		Order{101, 1, "LAP-1", 1, 7500000},
		Order{102, 2, "MOU-1", 2, 160000},
		Order{103, 1, "KEY-1", 1, 250000},
		Order{104, 3, "MON-1", 2, 3600000},
		Order{105, 2, "DSK-1", 1, 1200000},
	)

	// 1. A paginated API response: Repo → Map to DTO → Paginate → JSON
	dtos := Map(products.All(), func(p Product) ProductDTO {
		return ProductDTO{SKU: p.SKU, Name: p.Name, Price: p.Price.String()}
	})
	page := Paginate(dtos, 2, 2)
	js, _ := json.MarshalIndent(page, "", "  ")
	fmt.Printf("GET /products?page=2&perPage=2 (type %T)\n%s\n\n", page, js)

	// A page past the end is empty, not null and not a crash.
	empty, _ := json.Marshal(Paginate(dtos, 9, 2))
	fmt.Println("page 9:", string(empty))

	// 2. The same Get works for string and int IDs, with the same error handling.
	if c, err := customers.Get(2); err == nil {
		fmt.Println("\ncustomer 2:", c.Name, "from", c.City)
	}
	if _, err := customers.Get(99); errors.Is(err, ErrNotFound) {
		fmt.Println("lookup failed:", err)
	}
	if _, err := products.Get("PHN-1"); errors.Is(err, ErrNotFound) {
		fmt.Println("lookup failed:", err)
	}

	// 3. Reports with SumBy, GroupBy and Find
	allOrders := orders.All()
	fmt.Println("\ntotal revenue:", SumBy(allOrders, func(o Order) Money { return o.Total }))
	fmt.Println("items sold:   ", SumBy(allOrders, func(o Order) int { return o.Qty }))

	byCustomer := GroupBy(allOrders, func(o Order) int { return o.CustomerID })
	fmt.Println("\nspending per customer:")
	for _, c := range customers.All() {
		spent := SumBy(byCustomer[c.ID], func(o Order) Money { return o.Total })
		fmt.Printf("  %-6s %2d orders  %v\n", c.Name, len(byCustomer[c.ID]), spent)
	}

	dhaka := customers.Find(func(c Customer) bool { return c.City == "Dhaka" })
	fmt.Println("\ncustomers in Dhaka:", Map(dhaka, func(c Customer) string { return c.Name }))
}
```

### **Run the project**

```
go run .
```

Output:

```
GET /products?page=2&perPage=2 (type main.Page[main.ProductDTO])
{
  "items": [
    {
      "sku": "LAP-1",
      "name": "Laptop",
      "price": "৳75000.00"
    },
    {
      "sku": "MON-1",
      "name": "Monitor",
      "price": "৳18000.00"
    }
  ],
  "page": 2,
  "perPage": 2,
  "total": 5,
  "pages": 3
}

page 9: {"items":[],"page":9,"perPage":2,"total":5,"pages":3}

customer 2: Nadia from Chattogram
lookup failed: customer 99: not found
lookup failed: product PHN-1: not found

total revenue: ৳127100.00
items sold:    7

spending per customer:
  Rahim   2 orders  ৳77500.00
  Nadia   2 orders  ৳13600.00
  Karim   1 orders  ৳36000.00

customers in Dhaka: [Rahim Karim]
```

### **What did we practice?**

- **One `Repo` type, three uses**: `Repo[string, Product]`, `Repo[int, Customer]`, `Repo[int, Order]`. The type arguments are **inferred** from `NewRepo`'s `idOf` function
- **`ID cmp.Ordered`** allows `string` and `int` IDs, and lets `All()` sort by ID with `slices.Sorted`
- **`idOf func(T) ID`**: the repo doesn't know where each type keeps its ID; a function value (Lesson 17) tells it. This avoids needing an interface method on every type
- **`var zero T`** in `Get` for the "not found" case, plus a **wrapped sentinel error** (Lesson 23), so `errors.Is(err, ErrNotFound)` works for every repo
- **`Paginate[T]` and `Page[T]`**: `%T` shows `main.Page[main.ProductDTO]`. A page past the end returns `"items":[]`, not `null` (Lesson 18): `Filter` and `Paginate` start from non-nil slices
- **`Map`** converts `[]Product` → `[]ProductDTO` for the API, and `[]Customer` → `[]string` for printing
- **`SumBy[T, N Number]`** adds `Money` (allowed by `~int64`) and plain `int` quantities with the same function
- **`GroupBy`** + `SumBy` compute spending per customer in two lines

In Phase 6 this `Repo` gets a database version with the **same** method names. Code that uses it won't need to change, and Lesson 26 shows how an interface makes that swap clean.

## **12. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Making something generic that only ever uses one type    | Use the concrete type |
| Generic function that only calls methods                 | A plain interface parameter is simpler |
| `[T int64]` constraint, then `Money` doesn't fit         | `~int64` |
| `return nil` from a function returning `T`               | `var zero T; return zero` |
| Using `==` or `<` with `T any`                           | `comparable` / `cmp.Ordered` |
| Trying to add a type parameter to a method               | Write a top-level function |
| Expecting `[]Money` to be accepted as `[]fmt.Stringer`   | Make the function generic over `T fmt.Stringer` |
| Rewriting what `slices`/`maps` already do                | Check the standard library first |
| Forgetting the type argument on generic types: `var s Stack` | `var s Stack[string]` |

## **13. Practice exercises**

### **Exercise 1 — Small helpers**

Write and test:

- `Keys[K comparable, V any](m map[K]V) []K`
- `Uniq[T comparable](items []T) []T` (keep the first occurrence, keep order)
- `Chunk[T any](items []T, size int) [][]T` (`[1 2 3 4 5]`, size 2 → `[[1 2] [3 4] [5]]`)
- `Find[T any](items []T, f func(T) bool) (T, bool)` (use `var zero T`)

### **Exercise 2 — Generic `Set` operations**

Finish Lesson 18's Exercise 4 with generics: add `Union`, `Difference` and `Remove` to `Set[T]`. Use it with `string` skills **and** `int` product IDs. Why can't `Set[[]int]` exist?

### **Exercise 3 — Queue and `Must`**

Write `Queue[T]` with `Enqueue`, `Dequeue() (T, bool)`, `Peek() (T, bool)`, `Len()`. Then write a generic `Must[T any](v T, err error) T` that panics on error (Lesson 24), and use it as `cfg := Must(DecodeJSON[Config](data))`. When is `Must` acceptable?

### **Exercise 4 — Cache with expiry**

Write `Cache[K comparable, V any]` with `Set(k, v)`, `Get(k) (V, bool)`, and a time-to-live: entries older than `ttl` are treated as missing. Pass the clock in as `now func() time.Time` (Lesson 17's project), so you can test expiry without waiting.

### **Exercise 5 — Stats**

Write `Stats[T Number](nums []T) (minV, maxV T, avg float64)` and use it with `[]int`, `[]float64` and `[]Money`. What should it return for an empty slice, given that `slices.Min` panics on one (Lesson 24)?

### **Exercise 6 — Refactor your own code**

Look back at Lessons 17–23. Find two places where you wrote the same logic for different types (filters, set helpers, `getString`/`getInt` from the webhook processor, pagination in Lesson 18 Exercise 2). Rewrite one with generics, and **leave one alone**, writing a comment on why generics didn't help there.

### **Bonus — Extend the repository**

1. Add `Update(id ID, f func(*T) error) error`, which loads an item, lets `f` change it, and saves it back, returning `ErrNotFound` if missing
2. Add `SortedBy[T any, K cmp.Ordered](items []T, key func(T) K, desc bool) []T` and list customers by total spending, highest first
3. Add a generic `Index[ID, T]` that keeps a `map[string][]ID` (e.g. customers by city), updated on `Save`. What problems appear when an item's city changes?

## **Phase 3 progress**

**Interfaces, Error Handling & Generics**

# **6/7**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches ✅
- 22\. Standard Interfaces: `io.Reader` / `io.Writer` ✅
- 23\. Errors as Values ✅
- 24\. Defer, Panic & Recover ✅
- 25\. Generics ✅
- 26\. Interface Design + Phase 3 capstone

Next lesson — **Lesson 26: Interface Design + Phase 3 Capstone**: "accept interfaces, return structs", small interfaces defined where they're **used**, and when an interface is worth adding. Then the capstone: rebuild your `inv` CLI on a `Store` interface with a JSON-file implementation and an in-memory one, proper error types, and readers/writers, using everything from Phase 3.
