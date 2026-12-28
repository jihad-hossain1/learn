# **Phase 2 — Go Core Concepts**

## **Lesson 18: Slices & Maps Deep Dive**

Phase 2

Lesson 18 of 19

Intermediate

In Lessons 7 and 8 you learned how to *use* slices and maps. This lesson is about how they *work*, because most slice bugs come from not knowing what is inside a slice.

You will also learn the modern standard library for collections: the `slices`, `maps` and `cmp` packages, and the built-in `min`, `max` and `clear`. Older Go code (and many tutorials) write loops by hand for things these packages do in one line.

JavaScript comparison:

| JavaScript                       | Go                                          |
| -------------------------------- | ------------------------------------------- |
| `arr.includes(x)`                | `slices.Contains(s, x)`                     |
| `arr.findIndex(fn)`              | `slices.IndexFunc(s, fn)`                   |
| `arr.sort((a, b) => a.price - b.price)` | `slices.SortFunc(s, func(a, b T) int {...})` |
| `[...arr]` / `structuredClone`   | `slices.Clone(s)` (shallow copy)            |
| `arr.filter(fn)`                 | `slices.DeleteFunc(s, notFn)` or a loop      |
| `new Set()`                      | `map[T]struct{}`                            |
| `Object.keys(obj).sort()`        | `slices.Sorted(maps.Keys(m))`               |
| `Math.min(a, b, c)`              | `min(a, b, c)`                              |

One big difference: JavaScript arrays are always shared by reference. Go slices are **partly** shared, and that "partly" is what this lesson is about.

### **What you'll learn**

- The slice header: pointer, length, capacity
- Why changes inside a function sometimes show outside, and sometimes don't
- The `append` aliasing bug, and two ways to prevent it
- Preallocating with `make`
- `nil` slice vs empty slice, and why it matters for JSON APIs
- The `slices` and `cmp` packages: search, sort, multi-key sort, delete, insert
- Built-ins `min`, `max`, `clear`
- Maps deep dive: shared by reference, struct values, struct keys, the `maps` package
- Sets with `map[T]struct{}`, grouping and counting

## **1. What is inside a slice?**

A slice is a small struct of **three fields**, called the **slice header**:

```
slice header                     underlying array
┌──────────────┐
│ ptr  ────────┼──────────────▶ [ 1 | 2 | 3 | _ | _ ]
│ len  = 3     │
│ cap  = 5     │
└──────────────┘
```

- `ptr` points to an underlying array, where the data really lives
- `len` is how many elements you can use
- `cap` is how many fit before Go must allocate a new array

When you assign a slice or pass it to a function, Go copies the **header** (3 small fields), **not** the array. Both copies point to the same array.

### **Effect 1: changing elements inside a function is visible outside**

```go
func doubleAll(nums []int) {
	for i := range nums {
		nums[i] *= 2
	}
}

nums := []int{1, 2, 3}
doubleAll(nums)
fmt.Println(nums) // [2 4 6]
```

The function's header copy points to the same array, so it changes the caller's data.

### **Effect 2: `append` inside a function is NOT visible outside**

```go
func addItem(nums []int) {
	nums = append(nums, 99)
	fmt.Println("  inside:", nums)
}

addItem(nums)
fmt.Println("  outside:", nums)
```

```
  inside: [2 4 6 99]
  outside: [2 4 6]
```

`append` changes `len` (and maybe `ptr`), but only in the function's **copy** of the header. The caller's header still says `len = 3`.

**Fix: return the new slice.** That's why `append` itself works as `s = append(s, x)`:

```go
func addItemFixed(nums []int) []int {
	return append(nums, 99)
}

nums = addItemFixed(nums)
fmt.Println(nums) // [2 4 6 99]
```

| Inside a function you...      | Caller sees it? |
| ----------------------------- | --------------- |
| change `s[i]`                 | Yes             |
| `append` to `s`               | No: return the slice |
| reassign `s = something`      | No              |

## **2. Sub-slices share memory**

Slicing (`s[a:b]`) does **not** copy. It makes a new header pointing into the same array:

```go
prices := []int{100, 200, 300, 400, 500}
firstThree := prices[:3]
firstThree[0] = 999

fmt.Println(prices)                          // [999 200 300 400 500]
fmt.Println(len(firstThree), cap(firstThree)) // 3 5
```

Notice `cap(firstThree)` is **5**, not 3: the sub-slice can still "see" the rest of the array after its end. That leads to the most common slice bug in Go.

## **3. The `append` aliasing bug**

If a slice has spare capacity, `append` writes **into the existing array** instead of allocating a new one. When two slices share that array, they overwrite each other.

### **Bug A: two appends to the same base**

```go
base := make([]string, 3, 10)
copy(base, []string{"a", "b", "c"})

x := append(base, "x")
y := append(base, "y")

fmt.Println(x, y) // [a b c y] [a b c y]  ← x was overwritten!
```

`base` has room (cap 10), so both appends write into index 3 of the **same** array. The second one wins.

### **Bug B: appending to a sub-slice overwrites the original**

```go
weekdays := []string{"mon", "tue", "wed", "thu", "fri"}
early := weekdays[:2]
early = append(early, "HOLIDAY")

fmt.Println(weekdays) // [mon tue HOLIDAY thu fri]  ← "wed" is gone!
```

`early` has `len 2, cap 5`. The append fits inside the capacity, so it writes to index 2 of `weekdays`.

The program does not crash, and it does not warn you. It quietly corrupts data. That is why you must understand it.

## **4. Two ways to prevent it**

### **A. Copy first: `slices.Clone`**

```go
weekdays := []string{"mon", "tue", "wed", "thu", "fri"}
safe := slices.Clone(weekdays[:2])
safe = append(safe, "HOLIDAY")

fmt.Println(weekdays) // [mon tue wed thu fri]
fmt.Println(safe)     // [mon tue HOLIDAY]
```

`slices.Clone` makes a new array, so nothing is shared. Use it when you return part of a slice that the caller might change, or when you keep a slice that you received.

### **B. Limit the capacity: full slice expression `s[low:high:max]`**

The third number sets the capacity: `cap = max - low`.

```go
limited := weekdays[:2:2]
fmt.Println(len(limited), cap(limited)) // 2 2

limited = append(limited, "HOLIDAY") // no room → Go allocates a NEW array
fmt.Println(weekdays) // [mon tue wed thu fri]  ← safe
fmt.Println(limited)  // [mon tue HOLIDAY]
```

This avoids a copy until an `append` actually happens.

**Rule:** if you keep or return a slice that came from someone else, and either side might `append`, clone it.

## **5. Preallocate when you know the size**

When a slice runs out of capacity, `append` allocates a bigger array and **copies everything**. Here is how capacity grows when appending 2000 numbers one by one:

```go
var grow []int
lastCap := -1
for i := range 2000 {
	grow = append(grow, i)
	if cap(grow) != lastCap {
		fmt.Print(cap(grow), " ")
		lastCap = cap(grow)
	}
}
```

```
4 8 16 32 64 128 256 512 848 1280 1792 2560
```

That is 12 allocations and copies. (Your numbers may differ: the growth rule is an internal detail. Small slices roughly double, then growth slows down.)

If you know the final size, allocate once:

```go
ids := make([]int, 0, 1000) // len 0, cap 1000
fmt.Println(len(ids), cap(ids)) // 0 1000
```

Then `append` never needs to grow. Use this when converting one slice into another of the same size, which you will do all the time in API code (database rows → response structs).

> **Watch out:** `make([]int, 1000)` (len 1000) is different from `make([]int, 0, 1000)` (len 0). If you `append` to the first one, your data starts at index 1000, after 1000 zeros.

## **6. `nil` slice vs empty slice**

```go
var nilSlice []string    // nil: no array at all
emptySlice := []string{} // empty: an array of size 0

fmt.Println(len(nilSlice), len(emptySlice)) // 0 0
fmt.Println(nilSlice == nil, emptySlice == nil) // true false
```

Inside Go they behave the same: `len`, `range` and `append` all work on a nil slice.

```go
nilSlice = append(nilSlice, "ok") // fine
```

**But JSON sees a difference**, and that matters for APIs:

```go
type Resp struct {
	Items []string `json:"items"`
}

var r1 Resp                          // Items is nil
r2 := Resp{Items: []string{}}        // Items is empty

a, _ := json.Marshal(r1)
b, _ := json.Marshal(r2)
fmt.Println(string(a)) // {"items":null}
fmt.Println(string(b)) // {"items":[]}
```

A frontend doing `response.items.map(...)` crashes on `null`. **In API responses, make lists non-nil** (`[]T{}` or `make([]T, 0)`) when "no results" should be `[]`.

Inside your own code, prefer `len(s) == 0` over `s == nil` to check for "empty". It works for both.

## **7. The `slices` package**

The `slices` package (Go 1.21+) works with slices of any type. Import it with `import "slices"`.

Sample data for this section:

```go
type Product struct {
	Name     string
	Category string
	Price    int
}

products := []Product{
	{"Laptop", "electronics", 75000},
	{"Desk", "furniture", 12000},
	{"Mouse", "electronics", 800},
	{"Chair", "furniture", 6000},
	{"Monitor", "electronics", 18000},
}
```

### **A. Searching**

```go
names := []string{"Laptop", "Desk", "Mouse"}
fmt.Println(slices.Contains(names, "Desk")) // true
fmt.Println(slices.Index(names, "Mouse"))   // 2
fmt.Println(slices.Index(names, "Pen"))     // -1 (not found)

i := slices.IndexFunc(products, func(p Product) bool { return p.Price < 1000 })
fmt.Println(i, products[i].Name) // 2 Mouse

hasToys := slices.ContainsFunc(products, func(p Product) bool { return p.Category == "toys" })
fmt.Println(hasToys) // false
```

The `...Func` versions take a function, like your `ProductFilter` in Lesson 17.

### **B. Sorting simple values**

```go
n := []int{5, 2, 8, 1}
slices.Sort(n)
fmt.Println(n, slices.Max(n), slices.Min(n)) // [1 2 5 8] 8 1

pos, found := slices.BinarySearch(n, 5) // only on SORTED slices, very fast
fmt.Println(pos, found) // 2 true

slices.Reverse(n)
fmt.Println(n, slices.Equal(n, []int{8, 5, 2, 1})) // [8 5 2 1] true
```

`slices.Sort` **changes the slice in place**. It doesn't return a new one.

### **C. Sorting structs: `slices.SortFunc` + `cmp.Compare`**

`SortFunc` needs a function that compares `a` and `b` and returns:

- a **negative** number if `a` comes first
- **0** if they are equal
- a **positive** number if `b` comes first

`cmp.Compare(x, y)` returns exactly that for numbers and strings:

```go
byPrice := slices.Clone(products) // sort a copy, keep the original order
slices.SortFunc(byPrice, func(a, b Product) int {
	return cmp.Compare(a.Price, b.Price)
})
// Mouse Chair Desk Monitor Laptop
```

**Descending:** swap the arguments: `cmp.Compare(b.Price, a.Price)`.

### **D. Sorting by several fields: `cmp.Or`**

"By category A→Z, then by price high→low inside each category":

```go
slices.SortFunc(byPrice, func(a, b Product) int {
	return cmp.Or(
		cmp.Compare(a.Category, b.Category), // first key
		cmp.Compare(b.Price, a.Price),       // tie-breaker (b, a = descending)
	)
})
```

```
electronics/Laptop/75000  electronics/Monitor/18000  electronics/Mouse/800  furniture/Desk/12000  furniture/Chair/6000
```

`cmp.Or` returns its **first non-zero** argument. If the categories differ, that result wins. If they're equal (0), it moves to the price comparison. Add as many tie-breakers as you need.

`cmp.Or` is also handy for defaults, since it returns the first non-zero value:

```go
fmt.Println(cmp.Or("", "", "default")) // default
port := cmp.Or(configPort, 8080)       // 8080 if configPort is 0
```

`slices.SortStableFunc` is the same as `SortFunc` but keeps the original order of equal elements. Use it when that order matters.

### **E. Min/max of structs**

```go
cheapest := slices.MinFunc(products, func(a, b Product) int {
	return cmp.Compare(a.Price, b.Price)
})
fmt.Println(cheapest.Name) // Mouse
```

`slices.Min`, `Max`, `MinFunc` and `MaxFunc` **panic on an empty slice**. Check `len(s) > 0` first.

### **F. Deleting, inserting, combining**

Lesson 7 showed removing with `append(s[:i], s[i+1:]...)`. These are clearer:

```go
items := []string{"a", "b", "c", "d", "e"}
items = slices.Delete(items, 1, 3) // remove index 1 up to (not including) 3
fmt.Println(items) // [a d e]

scores := []int{90, 45, 72, 30, 88}
scores = slices.DeleteFunc(scores, func(s int) bool { return s < 50 }) // remove failing scores
fmt.Println(scores) // [90 72 88]

tags := []string{"go", "go", "sql", "sql", "go"}
slices.Sort(tags)
tags = slices.Compact(tags) // removes CONSECUTIVE duplicates, so sort first
fmt.Println(tags) // [go sql]

letters := []string{"a", "c"}
letters = slices.Insert(letters, 1, "b")
fmt.Println(letters) // [a b c]

all := slices.Concat([]int{1, 2}, []int{3}, []int{4, 5})
fmt.Println(all) // [1 2 3 4 5]
```

`Delete`, `DeleteFunc`, `Compact` and `Insert` **return** the new slice, like `append`. Always write `s = slices.Delete(s, ...)`. They also change the original array in place, so other slices sharing it (Section 2) will see changed data.

### **Quick reference**

| Need                          | Function |
| ----------------------------- | -------- |
| Is it there?                  | `Contains`, `ContainsFunc` |
| Where is it?                  | `Index`, `IndexFunc`, `BinarySearch` (sorted only) |
| Sort                          | `Sort`, `SortFunc`, `SortStableFunc` |
| Biggest / smallest            | `Max`, `Min`, `MaxFunc`, `MinFunc` |
| Remove                        | `Delete`, `DeleteFunc`, `Compact` |
| Add                           | `Insert`, `Concat` |
| Copy / compare / flip         | `Clone`, `Equal`, `Reverse` |

Full list: [pkg.go.dev/slices](https://pkg.go.dev/slices).

## **8. Built-ins: `min`, `max`, `clear` (Go 1.21+)**

No import needed:

```go
fmt.Println(min(3, 1, 2))           // 1
fmt.Println(max(2.5, 1.0))          // 2.5
fmt.Println(min("banana", "apple")) // apple

qty := 150
fmt.Println(min(max(qty, 1), 100)) // 100: "clamp" a value between 1 and 100
```

`min`/`max` take **separate values**. For a slice, use `slices.Min(s)`.

`clear` empties a map, or sets every element of a slice to its zero value:

```go
cache := map[string]int{"a": 1, "b": 2}
clear(cache)
fmt.Println(len(cache)) // 0

buf := []int{1, 2, 3}
clear(buf)
fmt.Println(buf, len(buf)) // [0 0 0] 3  ← length does NOT change
```

To make a slice empty but keep its capacity for reuse, write `buf = buf[:0]`.

## **9. Maps deep dive**

### **A. Maps are shared when passed**

A map value is a reference to the map's data, so a function **can** add and change entries, unlike `append` on a slice:

```go
stock := map[string]int{"Laptop": 5, "Mouse": 50, "Desk": 3}

restock := func(m map[string]int) { m["Desk"] += 10 }
restock(stock)
fmt.Println(stock["Desk"]) // 13
```

### **B. Copying a map: `maps.Clone`**

`backup := stock` does **not** copy, it's the same map. Use `maps.Clone`:

```go
backup := maps.Clone(stock)
backup["Laptop"] = 0
fmt.Println(stock["Laptop"], backup["Laptop"]) // 5 0
fmt.Println(maps.Equal(stock, backup))         // false
```

### **C. Sorted keys: `slices.Sorted(maps.Keys(m))`**

Map order is random (Lesson 8). For stable output:

```go
keys := slices.Sorted(maps.Keys(stock))
fmt.Println(keys) // [Desk Laptop Mouse]
```

`maps.Keys` returns an **iterator** (not a slice), and `slices.Sorted` collects it into a sorted slice. You'll learn how iterators work in Phase 9. For now, use this line as a recipe.

### **D. Other `maps` functions**

```go
maps.DeleteFunc(backup, func(k string, v int) bool { return v == 0 }) // remove sold-out items
maps.Copy(backup, map[string]int{"Pen": 100})                          // add/overwrite entries
fmt.Println(slices.Sorted(maps.Keys(backup))) // [Desk Mouse Pen]
```

### **E. You cannot change a struct field inside a map**

```go
type Inv struct{ Qty int }

inv := map[string]Inv{"Laptop": {5}}
inv["Laptop"].Qty = 10 // compile error
```

```
cannot assign to struct field inv["Laptop"].Qty in map
```

`inv["Laptop"]` gives you a **copy** of the struct, so changing it would be lost. Two fixes:

```go
// Fix 1: copy out, change, put back
item := inv["Laptop"]
item.Qty = 10
inv["Laptop"] = item

// Fix 2: store pointers
invPtr := map[string]*Inv{"Laptop": {5}}
invPtr["Laptop"].Qty = 10
```

Use Fix 1 for small structs. Use Fix 2 when you update often, but remember that a missing key returns a `nil` pointer, and `.Qty` on it would panic.

### **F. Structs as map keys**

Any **comparable** type can be a key, including structs of comparable fields. Great for composite keys:

```go
type StockKey struct {
	Warehouse string
	SKU       string
}

levels := map[StockKey]int{
	{"dhaka", "LAP-1"}: 5,
	{"ctg", "LAP-1"}:   2,
}
levels[StockKey{"dhaka", "LAP-1"}] -= 1

fmt.Println(levels[StockKey{"dhaka", "LAP-1"}])  // 4
fmt.Println(levels[StockKey{"sylhet", "LAP-1"}]) // 0 (missing key → zero value)
```

This is cleaner than building string keys like `"dhaka|LAP-1"`. Slices, maps and functions are **not** comparable, so they cannot be keys.

## **10. Sets with `map[T]struct{}`**

Go has no set type. Use a map where only the keys matter:

```go
seen := map[string]struct{}{}

for _, email := range []string{"a@x.com", "b@x.com", "a@x.com"} {
	if _, ok := seen[email]; ok {
		fmt.Println("duplicate:", email)
		continue
	}
	seen[email] = struct{}{}
}
fmt.Println(len(seen)) // 2
```

`struct{}` is the **empty struct**: it takes **zero bytes**, and `struct{}{}` is its only value. A `map[string]bool` also works and reads a bit easier (`if seen[email]`). Both are common; `struct{}` makes it clear there is no value to look at.

**Intersection** (items in both sets):

```go
setA := map[string]struct{}{"go": {}, "sql": {}, "docker": {}}
setB := map[string]struct{}{"go": {}, "rust": {}}

var both []string
for k := range setA {
	if _, ok := setB[k]; ok {
		both = append(both, k)
	}
}
fmt.Println(both) // [go]
```

## **11. Grouping and counting**

Two patterns you'll write in almost every report or API.

**Group** with `map[K][]V`. `append` to a missing key works, because the zero value is a nil slice:

```go
byCat := map[string][]Product{}
for _, p := range products {
	byCat[p.Category] = append(byCat[p.Category], p)
}

for _, cat := range slices.Sorted(maps.Keys(byCat)) {
	fmt.Println(cat, len(byCat[cat]))
}
// electronics 3
// furniture 2
```

**Count** with `map[K]int`. `++` on a missing key starts from 0:

```go
words := strings.Fields("go is fun and go is fast")
count := map[string]int{}
for _, w := range words {
	count[w]++
}
fmt.Println(count["go"], count["is"], count["rust"]) // 2 2 0
```

## **12. Practical project — Sales report API response**

An online shop receives orders. A payment webhook sometimes sends the same order **twice**. Build a JSON report with:

- duplicate orders removed (a **set**)
- number of unique customers (another **set**)
- revenue per category (**counting** map)
- top 3 products by revenue, ties broken by name (**`SortFunc` + `cmp.Or`**)
- lists that are `[]`, never `null`, in the JSON

```go
package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// ===== Input data =====

type LineItem struct {
	Product  string
	Category string
	Qty      int
	Price    int // taka per unit
}

type Order struct {
	ID       string
	Customer string
	Items    []LineItem
}

// ===== Report data =====

type ProductSales struct {
	Product string `json:"product"`
	Units   int    `json:"units"`
	Revenue int    `json:"revenue"`
}

type Report struct {
	Orders          int            `json:"orders"`
	UniqueCustomers int            `json:"uniqueCustomers"`
	Duplicates      []string       `json:"duplicates"`
	RevenueByCat    map[string]int `json:"revenueByCategory"`
	TopProducts     []ProductSales `json:"topProducts"`
}

// dedupe drops orders whose ID was already seen (e.g. a payment webhook sent twice).
func dedupe(orders []Order) (unique []Order, duplicates []string) {
	seen := make(map[string]struct{}, len(orders))
	unique = make([]Order, 0, len(orders))
	duplicates = []string{} // non-nil: JSON shows [] instead of null
	for _, o := range orders {
		if _, ok := seen[o.ID]; ok {
			duplicates = append(duplicates, o.ID)
			continue
		}
		seen[o.ID] = struct{}{}
		unique = append(unique, o)
	}
	return unique, duplicates
}

// topN returns a sorted copy: the caller's slice is never changed.
func topN(sales []ProductSales, n int) []ProductSales {
	sorted := slices.Clone(sales)
	slices.SortFunc(sorted, func(a, b ProductSales) int {
		return cmp.Or(
			cmp.Compare(b.Revenue, a.Revenue), // revenue, high → low
			cmp.Compare(a.Product, b.Product), // then name, A → Z
		)
	})
	return sorted[:min(n, len(sorted))]
}

func buildReport(orders []Order) Report {
	unique, duplicates := dedupe(orders)

	customers := map[string]struct{}{}
	revenueByCat := map[string]int{}
	byProduct := map[string]*ProductSales{}

	for _, o := range unique {
		customers[o.Customer] = struct{}{}
		for _, item := range o.Items {
			revenue := item.Qty * item.Price
			revenueByCat[item.Category] += revenue

			ps, ok := byProduct[item.Product]
			if !ok {
				ps = &ProductSales{Product: item.Product}
				byProduct[item.Product] = ps
			}
			ps.Units += item.Qty
			ps.Revenue += revenue
		}
	}

	sales := make([]ProductSales, 0, len(byProduct))
	for _, name := range slices.Sorted(maps.Keys(byProduct)) {
		sales = append(sales, *byProduct[name])
	}

	return Report{
		Orders:          len(unique),
		UniqueCustomers: len(customers),
		Duplicates:      duplicates,
		RevenueByCat:    revenueByCat,
		TopProducts:     topN(sales, 3),
	}
}

func main() {
	orders := []Order{
		{"ORD-1", "rahim", []LineItem{{"Laptop", "electronics", 1, 75000}, {"Mouse", "electronics", 2, 800}}},
		{"ORD-2", "nadia", []LineItem{{"Desk", "furniture", 1, 12000}, {"Chair", "furniture", 2, 6000}}},
		{"ORD-2", "nadia", []LineItem{{"Desk", "furniture", 1, 12000}, {"Chair", "furniture", 2, 6000}}},
		{"ORD-3", "rahim", []LineItem{{"Monitor", "electronics", 1, 18000}}},
		{"ORD-4", "karim", []LineItem{{"Chair", "furniture", 1, 6000}, {"Mouse", "electronics", 5, 800}}},
	}

	report := buildReport(orders)

	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Println("JSON error:", err)
		return
	}
	fmt.Println(string(data))
}
```

### **Run the project**

```
go run .
```

Output:

```json
{
  "orders": 4,
  "uniqueCustomers": 3,
  "duplicates": [
    "ORD-2"
  ],
  "revenueByCategory": {
    "electronics": 98600,
    "furniture": 30000
  },
  "topProducts": [
    {
      "product": "Laptop",
      "units": 1,
      "revenue": 75000
    },
    {
      "product": "Chair",
      "units": 3,
      "revenue": 18000
    },
    {
      "product": "Monitor",
      "units": 1,
      "revenue": 18000
    }
  ]
}
```

### **What did we practice?**

- `seen` and `customers` are **sets** (`map[string]struct{}`)
- `make(..., 0, len(orders))` **preallocates**, since we know the maximum size
- `duplicates = []string{}` makes JSON show `[]` when there are none (try changing it to `var duplicates []string` and look at the output with no duplicate orders)
- `byProduct` stores **pointers**, so `ps.Units += ...` updates the map entry directly (Section 9E)
- `slices.Sorted(maps.Keys(...))` gives a stable order before sorting by revenue
- Chair and Monitor both have revenue 18000; the `cmp.Or` tie-breaker puts them in name order, so the result is the same every run
- `topN` sorts a **clone**, so the caller's slice is untouched, and `min(n, len(sorted))` prevents a crash when there are fewer than `n` products
- `encoding/json` writes map keys in sorted order, which is why `revenueByCategory` is stable too

## **13. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| `append` inside a function and expecting the caller to see it | Return the slice: `s = add(s)` |
| Keeping a sub-slice and appending to it                  | `slices.Clone` or `s[a:b:b]` |
| Two `append`s from the same base slice                   | Clone the base for each, or build them separately |
| `make([]T, n)` then `append` (data starts at index n)    | `make([]T, 0, n)` |
| Returning a nil slice from an API (JSON `null`)          | Return `[]T{}` |
| `slices.Compact` without sorting first                   | Sort first; it only removes duplicates that are next to each other |
| `slices.Max` / `Min` on an empty slice (panic)           | Check `len(s) > 0` |
| `slices.BinarySearch` on an unsorted slice               | Sort first, or use `Index` |
| `copy := myMap` expecting a copy                         | `maps.Clone(myMap)` |
| `m[k].Field = x` with struct values                      | Copy out/put back, or store pointers |
| Printing or returning maps in "map order" and expecting it to be stable | Sort the keys |

## **14. Practice exercises**

### **Exercise 1 — Predict, then run**

Write down what each program prints **before** running it, then check:

```go
a := []int{1, 2, 3, 4}
b := a[1:3]
b[0] = 20
b = append(b, 30)
fmt.Println(a, b, len(b), cap(b))
```

```go
s := make([]int, 0, 2)
s1 := append(s, 1)
s2 := append(s, 2)
fmt.Println(s1, s2)
```

Explain each result using the slice header diagram.

### **Exercise 2 — Safe pagination**

Write `func page(items []string, pageNum, size int) []string` that returns one page (pages start at 1). It must:

- never panic (page too big → empty, non-nil slice)
- return a slice the caller can `append` to **without** changing `items`

Test with 7 items, page size 3, pages 1–4.

### **Exercise 3 — Employee sorting**

Given employees with `Name`, `Department`, `Salary` and `JoinedYear`, sort them by department A→Z, then salary high→low, then name A→Z, using one `slices.SortFunc` with `cmp.Or`. Print them as a table.

### **Exercise 4 — Set operations**

Write helper functions for `map[string]struct{}` (only for strings for now; in Phase 3 you'll make them work for any type with generics):

- `union(a, b)`, `intersection(a, b)`, `difference(a, b)` (in `a` but not `b`)
- `toSortedSlice(set) []string`

Use them to compare the skills required by a job with a candidate's skills: which match, which are missing, which are extra?

### **Exercise 5 — Group orders by customer**

Using the project's orders (after dedupe), build `map[string][]string` (customer → order IDs) and print each customer in alphabetical order with their order IDs and total spent.

### **Exercise 6 — Warehouse stock with struct keys**

Use `map[StockKey]int` with `StockKey{Warehouse, SKU}`. Write:

- `transfer(levels, from, to, sku string, qty int) bool`: moves stock, returns `false` (and changes nothing) if `from` has too little
- `totalBySKU(levels) map[string]int`: total stock per SKU across warehouses

### **Bonus — Clean up the project data**

Extend the sales report:

1. Remove line items with `Qty <= 0` using `slices.DeleteFunc` (careful: clone each order's items first, so the input data is not changed, and explain why that's needed).
2. Add `"bottomProducts"`: the 2 lowest-revenue products.
3. Add `"categoriesRanked"`: category names sorted by revenue, high → low.

## **Phase 2 progress**

**Go Core Concepts**

# **8/9**

- 11\. Strings and Runes ✅
- 12\. Packages and Modules ✅
- 13\. Go Standard Library ✅
- 14\. Working with JSON ✅
- 15\. File Handling ✅
- 16\. Custom Types, Type Conversion & Enums ✅
- 17\. Closures & Function Types ✅
- 18\. Slices & Maps Deep Dive ✅
- 19\. Building CLI Tools (Phase 2 capstone)

Next lesson — **Lesson 19: Building CLI Tools**: `os.Args`, the `flag` package, subcommands, stdin/stdout/stderr and exit codes, then the **Phase 2 capstone**: an inventory CLI that saves to a JSON file, using everything from Lessons 11–18.
