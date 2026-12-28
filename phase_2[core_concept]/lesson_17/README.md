# **Phase 2 — Go Core Concepts**

## **Lesson 17: Closures & Function Types**

Phase 2

Lesson 17 of 19

Intermediate

In Lesson 6 you learned that functions are values: you can store them in variables, pass them to other functions, and write anonymous functions. This lesson goes further. You will:

- give function signatures a **name** (function types)
- write functions that **remember state** (closures)
- write functions that **create** and **wrap** other functions

These ideas are everywhere in backend Go. HTTP middleware (Phase 5), sort comparisons (Lesson 18), `context` cancel functions (Phase 4) and test helpers (Phase 7) are all closures.

The lesson ends with the loop features that work closely with closures: `for i := range 10`, the Go 1.22 loop-variable change, and labeled `break`/`continue`.

You already know closures from JavaScript. They work the same way in Go:

| JavaScript / TypeScript                         | Go                                          |
| ----------------------------------------------- | ------------------------------------------- |
| `type Filter = (p: Product) => boolean`         | `type ProductFilter func(p Product) bool`    |
| `const next = counter(); next()`                | `next := counter(); next()`                  |
| Express middleware `(req, res, next) => {}`     | `func(next Handler) Handler`                 |
| `for (let i = 0; ...)` gives a new `i` per loop | Go 1.22+: new `i` per loop, too             |

### **What you'll learn**

- Function types and methods on function types
- What a closure is and what it captures
- Closure patterns: counters, ID generators, factories, private state, caches
- Higher-order functions: functions that take or return functions
- Wrapping functions (the middleware pattern)
- `for i := range n`
- Go 1.22 loop variables, and why older code had a famous bug
- Labeled `break` and `continue`, and the `break`-inside-`switch` trap

## **1. Recap: functions are values**

From Lesson 6:

```go
add := func(a, b int) int { return a + b }
fmt.Println(add(2, 3)) // 5
```

One new fact: the **zero value** of a function variable is `nil`, and calling a nil function crashes the program:

```go
var f func()
fmt.Println(f == nil) // true
f()                   // panic: runtime error: invalid memory address or nil pointer dereference
```

If a function variable might not be set, check `if f != nil` before calling it.

Functions can only be compared to `nil`. `f == g` does not compile, and a function cannot be a map key.

## **2. Function types**

Writing `func(a, b int) int` in every signature gets long. Give it a name, like you named `Money` in Lesson 16:

```go
type Operation func(a, b int) int

func calculate(a, b int, op Operation) int {
	return op(a, b)
}

add := func(a, b int) int { return a + b }
fmt.Println(calculate(10, 5, add))                                   // 15
fmt.Println(calculate(10, 5, func(a, b int) int { return a * b })) // 50
```

Any function with the matching signature can be passed as an `Operation`, with no conversion needed.

### **Practical example: filtering products**

```go
type Product struct {
	Name     string
	Price    int
	Category string
	Stock    int
}

type ProductFilter func(p Product) bool

func filterProducts(products []Product, keep ProductFilter) []Product {
	var result []Product
	for _, p := range products {
		if keep(p) {
			result = append(result, p)
		}
	}
	return result
}
```

```go
products := []Product{
	{"Laptop", 75000, "electronics", 5},
	{"Mouse", 800, "electronics", 0},
	{"Desk", 12000, "furniture", 3},
	{"Keyboard", 2500, "electronics", 10},
}

inStock := func(p Product) bool { return p.Stock > 0 }

for _, p := range filterProducts(products, inStock) {
	fmt.Print(p.Name, " ")
}
// Laptop Desk Keyboard
```

`filterProducts` doesn't know *how* to decide. The caller passes in the rule. This is the **strategy pattern**, and in Go it takes one function type instead of a class hierarchy.

### **Methods on function types**

A function type is a defined type, so (Lesson 16) it can have methods:

```go
type Validator func(s string) error

func (v Validator) Check(s string) {
	if err := v(s); err != nil {
		fmt.Println("invalid:", err)
		return
	}
	fmt.Println("ok:", s)
}

var notEmpty Validator = func(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("name is empty")
	}
	return nil
}

notEmpty.Check("Rahim") // ok: Rahim
notEmpty.Check("  ")    // invalid: name is empty
```

This looks unusual, but you will use it constantly: the standard library's `http.HandlerFunc` (Phase 5) is exactly this, a function type with a method.

## **3. What is a closure?**

A **closure** is a function that uses variables from the place where it was created, and keeps them alive after that place has finished.

```go
func counter() func() int {
	count := 0
	return func() int {
		count++
		return count
	}
}
```

`counter` returns, and normally its local variable `count` would be gone. But the inner function still uses `count`, so Go keeps it alive (on the heap, which you'll study in Phase 9).

```go
next := counter()
fmt.Println(next(), next(), next()) // 1 2 3

other := counter()
fmt.Println(other(), next()) // 1 4
```

Each call to `counter()` creates a **new** `count`. `next` and `other` each have their own, and they do not share it.

### **A closure captures the variable, not the value**

```go
x := 10
show := func() { fmt.Println("x is", x) }
x = 20
show() // x is 20
```

`show` does not copy `10` when it is created. It refers to the variable `x` itself, so it sees every later change. This is the key to every closure pattern below, and also to the loop bug in Section 8.

## **4. Closure patterns**

### **A. ID generator**

```go
func idGenerator(prefix string) func() string {
	next := 0
	return func() string {
		next++
		return fmt.Sprintf("%s-%04d", prefix, next)
	}
}

orderID := idGenerator("ORD")
invoiceID := idGenerator("INV")
fmt.Println(orderID(), orderID(), invoiceID(), orderID())
// ORD-0001 ORD-0002 INV-0001 ORD-0003
```

The closure captures both `prefix` (a parameter) and `next` (a local variable).

> This counter is **not safe** to call from several goroutines at the same time. You'll fix that with a mutex or `sync/atomic` in Phase 4.

### **B. Function factories — "configure once, use many times"**

```go
func percentOff(percent int) func(int) int {
	return func(price int) int {
		return price - price*percent/100
	}
}

tenOff := percentOff(10)
blackFriday := percentOff(40)
fmt.Println(tenOff(1000), blackFriday(1000)) // 900 600
```

Filters built by factories can be **combined**:

```go
func inCategory(category string) ProductFilter {
	return func(p Product) bool { return p.Category == category }
}

func cheaperThan(max int) ProductFilter {
	return func(p Product) bool { return p.Price < max }
}

// and combines several filters: a product must pass all of them.
func and(filters ...ProductFilter) ProductFilter {
	return func(p Product) bool {
		for _, f := range filters {
			if !f(p) {
				return false
			}
		}
		return true
	}
}

cheapElectronics := and(inCategory("electronics"), cheaperThan(5000))
for _, p := range filterProducts(products, cheapElectronics) {
	fmt.Print(p.Name, " ")
}
// Mouse Keyboard
```

Small functions, combined into bigger rules. This is how query builders and validation libraries work.

### **C. Private state**

Closures can hide data so it can only be changed through the functions you give out:

```go
func newAccount(initial int) (deposit func(int), balance func() int) {
	total := initial
	deposit = func(amount int) { total += amount }
	balance = func() int { return total }
	return
}

deposit, balance := newAccount(500)
deposit(250)
deposit(100)
fmt.Println("balance:", balance()) // balance: 850
```

Both functions share the **same** `total`. Nobody else can reach it. (In real code you'd usually use a struct with methods, which is easier to read when there are more than two operations. Know both.)

### **D. Cache (memoization)**

```go
func memoSlowSquare() func(int) int {
	cache := map[int]int{}
	return func(n int) int {
		if v, ok := cache[n]; ok {
			fmt.Println("  cache hit for", n)
			return v
		}
		time.Sleep(10 * time.Millisecond) // pretend this is slow (DB call, API call)
		cache[n] = n * n
		return cache[n]
	}
}

square := memoSlowSquare()
fmt.Println(square(12)) // 144 (slow)
fmt.Println(square(12)) // cache hit for 12, then 144 (fast)
```

The cache map lives inside the closure, so the caller cannot see it or break it.

## **5. Wrapping functions — the middleware pattern**

A function can **take** a function and **return** a new one that adds behaviour before or after it:

```go
type Handler func(name string) string

func withLogging(next Handler) Handler {
	return func(name string) string {
		fmt.Println("→ calling with", name)
		result := next(name)
		fmt.Println("← returned", result)
		return result
	}
}

func withUpper(next Handler) Handler {
	return func(name string) string {
		return next(strings.ToUpper(name))
	}
}
```

```go
hello := func(name string) string { return "Hello, " + name }

greet := withLogging(withUpper(hello))
greet("rahim")
```

Output:

```
→ calling with rahim
← returned Hello, RAHIM
```

The call goes `withLogging` → `withUpper` → `hello`, and back. This is **exactly** the shape of HTTP middleware in Go:

```go
func withAuth(next http.Handler) http.Handler { ... } // Phase 5
```

It's like Express's `app.use(...)`, written as plain functions. Learn the shape now and Phase 5 will be easy.

## **6. `for i := range n` (Go 1.22+)**

Counting loops got shorter in Go 1.22:

```go
// old style, still valid
for i := 0; i < 3; i++ {
	fmt.Print(i, " ")
}

// Go 1.22+
for i := range 3 {
	fmt.Print(i, " ") // 0 1 2
}

// don't need the number?
for range 3 {
	fmt.Print("hi ") // hi hi hi
}
```

`range n` counts from `0` to `n-1`. Use it for simple counting. Use the classic three-part loop when you need a different start, step or condition (for example `for i := 10; i > 0; i -= 2`).

## **7. Go 1.22 loop variables — the famous bug that was fixed**

Closures capture **variables** (Section 3). Inside a loop, that raises a question: does each iteration get its own variable, or do they share one?

```go
var printers []func()
for i := 0; i < 3; i++ {
	printers = append(printers, func() { fmt.Print(i, " ") })
}
for _, p := range printers {
	p()
}
```

| `go` line in `go.mod` | Output  | Why |
| --------------------- | ------- | --- |
| `go 1.21` or older    | `3 3 3` | One `i` shared by all iterations; it ends at 3, and all closures see it |
| `go 1.22` or newer    | `0 1 2` | Each iteration gets a **new** `i`, so each closure has its own |

This bug caused real production problems for years, especially with goroutines (`go func() { use(i) }()`). Go 1.22 fixed it.

Two important details:

1. **The `go` line in `go.mod` decides**, not the Go version installed on your machine. An old project with `go 1.20` in `go.mod` still has the old behaviour, even when you build it with Go 1.25. Remember this when you read older code or tutorials: many show the workaround `i := i`, which is no longer needed.
2. The fix only applies to variables **declared by the loop**. A variable declared *outside* the loop is still shared:

```go
total := 0
var adders []func()
for _, n := range []int{1, 2, 3} {
	adders = append(adders, func() { total += n }) // n: one per iteration; total: shared
}
for _, a := range adders {
	a()
}
fmt.Println("total", total) // total 6
```

Here sharing `total` is what we want. Just know which variables are shared.

## **8. Labeled `break` and `continue`**

In nested loops, `break` and `continue` only affect the **innermost** loop. To control an outer loop, give it a **label**: a name followed by `:` on the line before the loop.

### **A. `break label` — stop searching**

```go
shelves := [][]string{
	{"Mouse", "Cable"},
	{"Laptop", "Monitor", "Webcam"},
	{"Desk"},
}
target := "Monitor"
found := false

search:
	for row, shelf := range shelves {
		for col, item := range shelf {
			if item == target {
				fmt.Printf("found %s at shelf %d, slot %d\n", target, row, col)
				found = true
				break search // leaves BOTH loops
			}
		}
	}

fmt.Println("found:", found)
```

Output:

```
found Monitor at shelf 1, slot 1
found: true
```

Without the label, `break` would only leave the inner loop, and the search would keep checking the next shelves.

### **B. `continue label` — skip to the next outer item**

```go
orders := [][]int{{100, 200}, {50, -1, 70}, {300}}

orders:
	for i, items := range orders {
		sum := 0
		for _, price := range items {
			if price < 0 {
				fmt.Printf("order %d: skipped, bad price\n", i)
				continue orders // skip the rest of THIS order
			}
			sum += price
		}
		fmt.Printf("order %d: total %d\n", i, sum)
	}
```

Output:

```
order 0: total 300
order 1: skipped, bad price
order 2: total 300
```

### **C. The `break`-inside-`switch` trap**

Inside a `switch` (or `select`, Phase 4), a plain `break` leaves the **switch**, not the loop:

```go
commands := []string{"add", "list", "quit", "add"}

for _, cmd := range commands {
	switch cmd {
	case "quit":
		break // only leaves the switch!
	}
	fmt.Print(cmd, " ")
}
// add list quit add   ← "quit" did not stop the loop
```

Use a label to leave the loop:

```go
loop:
	for _, cmd := range commands {
		switch cmd {
		case "quit":
			fmt.Println("bye")
			break loop
		default:
			fmt.Println("running", cmd)
		}
	}
```

Output:

```
running add
running list
bye
```

This trap matters for CLI menus (Lesson 19) and for `for { select { ... } }` loops in Phase 4.

**Label style:** short lowercase names (`search`, `loop`, `orders`), placed right before the loop. If you need labels a lot, consider moving the inner loop into its own function that `return`s. That's often clearer.

## **9. Practical project — Checkout pricing engine**

A shop runs several carts through checkout. Discounts are **rules**: function values built by factories, applied in order. A cart with an out-of-stock item is rejected **as a whole**, using `continue` with a label. Order IDs come from a closure.

```go
package main

import (
	"fmt"
	"time"
)

// ===== Types =====

type Item struct {
	Name  string
	Price int // taka
	Qty   int
}

type Cart struct {
	Customer string
	Items    []Item
}

// PriceRule takes the current total and returns the new total plus a note.
// An empty note means the rule did not apply.
type PriceRule func(total int) (newTotal int, note string)

// ===== Rule factories (each returns a closure) =====

func percentOff(percent int) PriceRule {
	return func(total int) (int, string) {
		discount := total * percent / 100
		return total - discount, fmt.Sprintf("%d%% off: -%d", percent, discount)
	}
}

func flatOffAbove(minSpend, amount int) PriceRule {
	return func(total int) (int, string) {
		if total < minSpend {
			return total, ""
		}
		return total - amount, fmt.Sprintf("%d off orders over %d: -%d", amount, minSpend, amount)
	}
}

// happyHour applies only between two hours. The clock is passed in as a
// function, so we can fake the time (useful for tests in Phase 7).
func happyHour(fromHour, toHour, percent int, now func() time.Time) PriceRule {
	rule := percentOff(percent)
	return func(total int) (int, string) {
		h := now().Hour()
		if h < fromHour || h >= toHour {
			return total, ""
		}
		newTotal, note := rule(total)
		return newTotal, "happy hour " + note
	}
}

// ===== Helpers built from closures =====

func idGenerator(prefix string) func() string {
	next := 0
	return func() string {
		next++
		return fmt.Sprintf("%s-%04d", prefix, next)
	}
}

func applyRules(total int, rules ...PriceRule) int {
	for _, rule := range rules {
		newTotal, note := rule(total)
		if note != "" {
			fmt.Println("    ", note)
		}
		total = newTotal
	}
	return total
}

// ===== main =====

func main() {
	stock := map[string]int{"Laptop": 5, "Mouse": 50, "Keyboard": 0, "Monitor": 2}

	fakeClock := func() time.Time {
		return time.Date(2026, 12, 28, 18, 30, 0, 0, time.Local) // 6:30 PM
	}

	rules := []PriceRule{
		flatOffAbove(50000, 2000),
		happyHour(18, 20, 5, fakeClock),
	}

	nextOrderID := idGenerator("ORD")

	carts := []Cart{
		{"Rahim", []Item{{"Laptop", 75000, 1}, {"Mouse", 800, 2}}},
		{"Karim", []Item{{"Mouse", 800, 1}, {"Keyboard", 2500, 1}}},
		{"Nadia", []Item{{"Monitor", 18000, 2}}},
	}

carts:
	for _, cart := range carts {
		subtotal := 0
		for _, item := range cart.Items {
			if stock[item.Name] < item.Qty {
				fmt.Printf("%s: rejected, %s is out of stock\n", cart.Customer, item.Name)
				continue carts // skip the whole cart, not just this item
			}
			subtotal += item.Price * item.Qty
		}

		id := nextOrderID()
		fmt.Printf("%s %s: subtotal %d\n", id, cart.Customer, subtotal)
		total := applyRules(subtotal, rules...)
		fmt.Printf("     total %d\n", total)

		for _, item := range cart.Items {
			stock[item.Name] -= item.Qty
		}
	}

	fmt.Println("stock left:", stock)
}
```

### **Run the project**

```
go run .
```

Output:

```
ORD-0001 Rahim: subtotal 76600
     2000 off orders over 50000: -2000
     happy hour 5% off: -3730
     total 70870
Karim: rejected, Keyboard is out of stock
ORD-0002 Nadia: subtotal 36000
     happy hour 5% off: -1800
     total 34200
stock left: map[Keyboard:0 Laptop:4 Monitor:0 Mouse:48]
```

### **What did we practice?**

- `PriceRule` is a **function type**; every discount is just a function with that signature
- `percentOff`, `flatOffAbove`, `happyHour` are **factories** that return closures holding their settings
- `happyHour` reuses another closure (`percentOff`) inside itself
- The clock is a **function parameter** (`now func() time.Time`). In the real program you pass `time.Now`; in a test you pass a fake time. This idea is called **dependency injection**, and it comes back in Phase 7
- `nextOrderID` keeps its counter between calls. Karim's cart was rejected, so no ID was used up
- `continue carts` rejects the whole cart, not just one item
- Adding a new discount means writing one new factory. `applyRules` never changes

Notice the stock check runs **before** stock is reduced, so a rejected cart never changes stock halfway. Checking everything first, then changing, is a habit you'll need again for database transactions in Phase 6.

## **10. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Calling a function variable that is `nil`                | Check `if f != nil`, or always give it a default |
| Expecting a closure to keep the value from when it was created | It sees the variable's **current** value; copy it into a new variable if you need a snapshot |
| Writing `i := i` inside loops in new code                | Not needed with `go 1.22+` in `go.mod` |
| Reading old code and missing the shared-loop-variable bug | Check the `go` line in `go.mod` |
| `break` inside `switch` to stop a loop                   | Use a labeled `break` |
| Labels everywhere, hard to follow                        | Move the inner loop into a function and `return` |
| Closure-held state called from many goroutines           | Needs a mutex (Phase 4) |
| Very large state captured in a long-lived closure        | It stays in memory as long as the closure does |

## **11. Practice exercises**

### **Exercise 1 — Running average**

Write `func averager() func(float64) float64`. Each call adds a number and returns the average so far:

```go
avg := averager()
avg(10) // 10
avg(20) // 15
avg(60) // 30
```

### **Exercise 2 — Product sorter strategy**

Write `type LessFunc func(a, b Product) bool` and a function `sortProducts(products []Product, less LessFunc)` using any simple sort you like (bubble sort is fine). Sort the product list by price, then by name, by passing two different functions. (In Lesson 18 you'll replace your sort with `slices.SortFunc`.)

### **Exercise 3 — Rate limiter (simple)**

Write `func allowN(max int) func() bool` that returns `true` for the first `max` calls and `false` after that. Use it to allow only 3 login attempts:

```go
attempt := allowN(3)
for i := range 5 {
	fmt.Println("attempt", i+1, attempt())
}
```

### **Exercise 4 — Middleware chain**

Using `type Handler func(name string) string`, write:

- `withTrim(next Handler) Handler`: trims spaces from the input
- `withDefault(next Handler) Handler`: uses `"guest"` if the input is empty
- `withTiming(next Handler) Handler`: prints how long the call took (`time.Since`)

Combine all three around a greeting function. Then try a different order: does `withDefault(withTrim(...))` give the same result as `withTrim(withDefault(...))` for the input `"   "`? Explain why.

### **Exercise 5 — Seat booking with labels**

A cinema is a `[][]bool` (`true` = booked). Write a function that finds the **first row with 2 free seats next to each other**, using a labeled `break`. Print the row and seat numbers, or "sold out".

### **Exercise 6 — Menu loop**

Write a loop over the commands `[]string{"add", "list", "help", "exit", "list"}` that uses a `switch` and stops at `"exit"` with a labeled `break`. Then write the same loop as a function that `return`s instead of using a label. Which one do you prefer?

### **Bonus — Extend the pricing engine**

Add to the project:

1. A `couponCode(code string, percent int, entered string) PriceRule` rule that only applies when the customer entered the right code (add a `Coupon` field to `Cart`, and build the rules per cart).
2. A `maxDiscount(limit int, rules ...PriceRule) PriceRule` rule that runs the inner rules but never gives more than `limit` taka off in total.
3. Make `happyHour` use the real clock (`time.Now`) and test it at different times by changing only the fake clock.

## **Phase 2 progress**

**Go Core Concepts**

# **7/9**

- 11\. Strings and Runes ✅
- 12\. Packages and Modules ✅
- 13\. Go Standard Library ✅
- 14\. Working with JSON ✅
- 15\. File Handling ✅
- 16\. Custom Types, Type Conversion & Enums ✅
- 17\. Closures & Function Types ✅
- 18\. Slices & Maps Deep Dive
- 19\. Building CLI Tools (Phase 2 capstone)

Next lesson — **Lesson 18: Slices & Maps Deep Dive**: how slices share memory (and the `append` bug that comes from it), the `slices`, `maps` and `cmp` packages, `min`/`max`/`clear`, and sets with `map[T]struct{}`.
