# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 23: Errors as Values**

Phase 3

Lesson 23 of 26 (Phase 3: 4 of 7)

Intermediate

You've written `if err != nil` hundreds of times. This lesson explains what an error really is, and how to design errors so the code that receives them can **decide what to do**: retry, show a message, return a 404, or wake up a developer.

Go has **no exceptions**. An error is a normal value, returned like any other:

```go
n, err := strconv.Atoi("12a")
if err != nil {
	fmt.Println("could not parse:", err)
}
// could not parse: strconv.Atoi: parsing "12a": invalid syntax
```

And `error` is just an interface (Lesson 20):

```go
type error interface {
	Error() string
}
```

Any type with an `Error() string` method is an error. Everything in this lesson builds on that one fact.

TypeScript / NestJS comparison:

| TypeScript / NestJS                              | Go                                          |
| ------------------------------------------------ | ------------------------------------------- |
| `throw new Error("not found")`                   | `return errors.New("not found")`            |
| `try { ... } catch (e) { ... }`                  | `if err != nil { ... }` right after the call |
| `class StockError extends Error { available }`   | `type StockError struct { Available int }` + `Error()` |
| `if (e instanceof StockError)`                   | `errors.As(err, &stockErr)`                 |
| `new Error("load failed", { cause: e })`         | `fmt.Errorf("load failed: %w", err)`        |
| `throw new NotFoundException()` → 404 (filters)  | map errors to status codes yourself (Section 10) |
| `AggregateError`                                 | `errors.Join`                               |

**Why values, not exceptions?** In TypeScript, any function call might throw, and nothing in its signature tells you. In Go, a function that can fail **says so** in its return type, and the error is handled right where it happens. It's more typing, but you can always see every way your code can fail.

### **What you'll learn**

- Creating errors: `errors.New`, `fmt.Errorf`, and message style
- The basic rules of handling errors
- Sentinel errors and `errors.Is`
- Wrapping with `%w`, and the error chain
- Custom error types and `errors.As`
- Custom types that wrap another error (`Unwrap`)
- Several errors at once: `errors.Join`
- Choosing between sentinel, custom type, and plain error
- Turning errors into HTTP status codes

## **1. Creating errors**

```go
e1 := errors.New("disk full")              // fixed message
e2 := fmt.Errorf("user %d not found", 42)   // formatted message

fmt.Println(e1, "|", e2) // disk full | user 42 not found
```

Every call to `errors.New` creates a **new, different** error, even with the same text:

```go
fmt.Println(errors.New("x") == errors.New("x")) // false
```

That matters in Section 3.

### **Message style (Go convention)**

| Do                                   | Don't                                     |
| ------------------------------------ | ----------------------------------------- |
| `"open config: file not found"`      | `"Open config: File not found."`          |
| lowercase start, no final period     | Capitals or punctuation at the end        |
| describe what failed                 | `"error: ..."` or `"failed: ..."` prefixes (the caller already knows it's an error) |

Why? Errors get **combined**: `"place order 7: reserve: not found"`. Capitals and periods in the middle of that look wrong.

## **2. Rules for handling errors**

1. **Check every error.** `x, _ := f()` throws the error away. Only do that when you are sure it can't fail, and say why in a comment.
2. **Return early.** Handle the error and leave; keep the happy path unindented:

   ```go
   p, err := getProduct(sku)
   if err != nil {
   	return fmt.Errorf("checkout: %w", err)
   }
   // continue with p...
   ```

3. **When there's an error, ignore the other return values.** `getProduct` returns `nil, err`; don't use `p`.
4. **Handle an error once.** Either *return* it (with context) **or** *log* it and deal with it. Don't do both: logging and returning at every layer prints the same error five times.

## **3. Sentinel errors and `errors.Is`**

A **sentinel error** is a package-level error variable that means one specific thing. Callers compare against it:

```go
var ErrNotFound = errors.New("not found")
var ErrOutOfStock = errors.New("out of stock")

var stock = map[string]int{"laptop": 5, "mouse": 0}

func findStock(sku string) (int, error) {
	qty, ok := stock[sku]
	if !ok {
		return 0, ErrNotFound
	}
	return qty, nil
}
```

```go
_, err := findStock("phone")
fmt.Println(err == ErrNotFound)          // true
fmt.Println(errors.Is(err, ErrNotFound)) // true
```

Naming: `Err` + description, exported so other packages can check it. You've met standard ones already:

| Sentinel             | Meaning |
| -------------------- | ------- |
| `io.EOF`             | end of input (Lesson 22) |
| `os.ErrNotExist`     | file doesn't exist (Lesson 19's `Load`) |
| `sql.ErrNoRows`      | query found nothing (Phase 6) |
| `http.ErrServerClosed` | server shut down normally (Phase 5) |

Both `==` and `errors.Is` worked above. But use **`errors.Is`**, always. The next section shows why.

## **4. Wrapping errors with `%w`**

A bare `not found` deep in your logs is useless: *what* wasn't found, and while doing *what*? Each layer should add **context** as the error travels up. `fmt.Errorf` with the **`%w`** verb wraps the original error inside a new one:

```go
func reserve(sku string, qty int) error {
	have, err := findStock(sku)
	if err != nil {
		return fmt.Errorf("reserve %d × %s: %w", qty, sku, err)
	}
	if have < qty {
		return fmt.Errorf("reserve %d × %s: %w", qty, sku, ErrOutOfStock)
	}
	stock[sku] -= qty
	return nil
}

func placeOrder(orderID int, sku string, qty int) error {
	if err := reserve(sku, qty); err != nil {
		return fmt.Errorf("place order %d: %w", orderID, err)
	}
	return nil
}
```

```go
err := placeOrder(1001, "phone", 1)
fmt.Println(err)
// place order 1001: reserve 1 × phone: not found

fmt.Println(err == ErrNotFound)          // false  ← == only checks the outer error
fmt.Println(errors.Is(err, ErrNotFound)) // true   ← Is looks through every layer
```

The message reads like a path from the top down to the cause. And the original `ErrNotFound` is still **inside**, where `errors.Is` can find it.

### **The error chain**

Wrapping builds a chain. `errors.Unwrap` peels off one layer:

```go
e := placeOrder(1003, "phone", 1)
for e != nil {
	fmt.Printf("  %T: %v\n", e, e)
	e = errors.Unwrap(e)
}
```

```
  *fmt.wrapError: place order 1003: reserve 1 × phone: not found
  *fmt.wrapError: reserve 1 × phone: not found
  *errors.errorString: not found
```

`errors.Is(err, target)` walks this chain and returns `true` if **any** link matches. You'll rarely call `Unwrap` yourself; `Is` and `As` do it.

### **`%w` vs `%v`**

```go
broken := fmt.Errorf("place order: %v", ErrNotFound)
fmt.Println(broken)                         // place order: not found
fmt.Println(errors.Is(broken, ErrNotFound)) // false  ← chain broken!
```

`%v` copies only the **text**. The message looks identical, but the original error is gone.

| Use   | When |
| ----- | ---- |
| `%w`  | Callers may need to check the cause (`errors.Is` / `As`). The usual choice |
| `%v`  | You deliberately **hide** the cause, e.g. so callers don't depend on another package's internal errors |

You can use `%w` more than once in one `fmt.Errorf`; `errors.Is` then matches any of them:

```go
both := fmt.Errorf("sync failed: %w; also %w", ErrNotFound, ErrOutOfStock)
fmt.Println(errors.Is(both, ErrNotFound), errors.Is(both, ErrOutOfStock)) // true true
```

### **Standard library errors are wrapped too**

```go
_, err := os.Open("missing.txt")
fmt.Println(err)                            // open missing.txt: no such file or directory
fmt.Println(errors.Is(err, os.ErrNotExist)) // true
```

The real error is a `*fs.PathError` with the operating system's error inside. `errors.Is` finds `os.ErrNotExist` through it.

## **5. Custom error types and `errors.As`**

A sentinel says **what kind** of problem happened, but carries no data. When the caller needs **details** (which product, how many are left), make an error **type**:

```go
type StockError struct {
	SKU       string
	Requested int
	Available int
}

func (e *StockError) Error() string {
	return fmt.Sprintf("only %d of %s available, requested %d", e.Available, e.SKU, e.Requested)
}

func reserve2(sku string, qty int) error {
	have, ok := stock[sku]
	if !ok {
		return fmt.Errorf("reserve %s: %w", sku, ErrNotFound)
	}
	if have < qty {
		return &StockError{SKU: sku, Requested: qty, Available: have}
	}
	return nil
}
```

To get the details back, use **`errors.As`**. It searches the chain for an error of a given **type**, and if it finds one, puts it into your variable:

```go
err := reserve2("mouse", 3)
wrapped := fmt.Errorf("checkout: %w", err)
fmt.Println(wrapped) // checkout: only 0 of mouse available, requested 3

var se *StockError
if errors.As(wrapped, &se) {
	fmt.Printf("SKU=%s requested=%d available=%d short=%d\n",
		se.SKU, se.Requested, se.Available, se.Requested-se.Available)
}
// SKU=mouse requested=3 available=0 short=3
```

Read `errors.As(wrapped, &se)` as: "is there a `*StockError` anywhere in `wrapped`? If yes, put it in `se` and return true."

Details to get right:

- **Pass a pointer to your variable**: `&se`. Since `se` is already a `*StockError`, `&se` is a `**StockError`. That's correct. Forget the `&` and it still compiles, but `go vet` warns you (`second argument to errors.As must be a non-nil pointer ...`), and running it panics with `errors: target must be a non-nil pointer`
- The variable's type must match **how you return the error**. `Error()` has a pointer receiver and you `return &StockError{...}`, so look for `*StockError`
- It's the **type-assertion idea from Lesson 21**, but it searches the whole chain. Don't write `err.(*StockError)` on errors; it fails as soon as someone wraps the error

| Want to know...                                   | Use |
| ------------------------------------------------- | --- |
| "Is it **this specific** error value?"            | `errors.Is(err, ErrNotFound)` |
| "Is it **this type** of error? Give me its data." | `errors.As(err, &target)` |

### **Remember the nil interface trap**

From Lesson 21: never keep a `var se *StockError` and `return se` as an `error`. When `se` is nil, the caller still sees a non-nil error. Return `&StockError{...}` for failure and literally `nil` for success, as `reserve2` does.

## **6. Custom types that wrap another error: `Unwrap`**

A custom error type can also **hold another error**, to add structured data **and** keep the cause. Give it an `Unwrap() error` method so `errors.Is` / `As` can look inside:

```go
type QueryError struct {
	Query string
	Err   error
}

func (e *QueryError) Error() string { return "query " + strconv.Quote(e.Query) + ": " + e.Err.Error() }
func (e *QueryError) Unwrap() error { return e.Err }
```

```go
qe := &QueryError{Query: "SELECT * FROM products", Err: ErrNotFound}
outer := fmt.Errorf("load catalog: %w", qe)

fmt.Println(outer)
// load catalog: query "SELECT * FROM products": not found

fmt.Println(errors.Is(outer, ErrNotFound)) // true: through fmt's wrap, then through Unwrap()

var q *QueryError
fmt.Println(errors.As(outer, &q), q.Query) // true SELECT * FROM products
```

Without the `Unwrap` method, `errors.Is(outer, ErrNotFound)` would be `false`. The chain would stop at `QueryError`.

This is exactly how `*fs.PathError` works: `Op` and `Path` fields, plus `Err` and an `Unwrap` method:

```go
var pathErr *fs.PathError
if errors.As(err, &pathErr) {
	fmt.Println("op:", pathErr.Op, "path:", pathErr.Path, "err:", pathErr.Err)
}
// op: open path: missing.txt err: no such file or directory
```

## **7. Several errors at once: `errors.Join`**

Validation should report **every** problem at once, not one per attempt. Collect them and combine with `errors.Join`:

```go
type ValidationError struct {
	Field   string
	Message string
}

func (e ValidationError) Error() string { return e.Field + ": " + e.Message }

type Signup struct {
	Name  string
	Email string
	Age   int
}

func validate(s Signup) error {
	var errs []error
	if s.Name == "" {
		errs = append(errs, ValidationError{"name", "is required"})
	}
	if len(s.Email) < 3 {
		errs = append(errs, ValidationError{"email", "is too short"})
	}
	if s.Age < 18 {
		errs = append(errs, ValidationError{"age", "must be 18 or older"})
	}
	return errors.Join(errs...) // nil if errs is empty!
}
```

```go
err := validate(Signup{Name: "", Email: "a", Age: 15})
fmt.Println(err)
```

```
name: is required
email: is too short
age: must be 18 or older
```

- `errors.Join` returns **`nil`** when given no errors (or only nil ones), so `return errors.Join(errs...)` is safe for the success case too
- Its message puts each error on **its own line**. Remember that when logging (the project replaces `\n` with `; `)
- `errors.Is` and `errors.As` search **all** joined errors. `errors.As(err, &ve)` gives you the **first** match
- To get **all** of them, the joined error has an `Unwrap() []error` method (a slice, not one error). Check for it with a type assertion to an anonymous interface (Lesson 21):

```go
if joined, ok := err.(interface{ Unwrap() []error }); ok {
	for _, e := range joined.Unwrap() {
		var v ValidationError
		if errors.As(e, &v) {
			fmt.Printf("  field %q: %s\n", v.Field, v.Message)
		}
	}
}
```

```
  field "name": is required
  field "email": is too short
  field "age": must be 18 or older
```

`ValidationError` uses a **value** receiver and is created as a value (`ValidationError{...}`, no `&`), so `errors.As` targets a `ValidationError`, not a pointer. Both styles work; be consistent per type.

## **8. Choosing an error style**

| Style                         | Example                         | Use when the caller needs... |
| ----------------------------- | ------------------------------- | ---------------------------- |
| **Plain error** (`errors.New`, `fmt.Errorf` without `%w`) | `fmt.Errorf("invalid config line %d", n)` | nothing but a message to show or log |
| **Sentinel** (`var ErrX = errors.New(...)`) | `ErrNotFound`, `io.EOF` | to **check which** problem happened (`errors.Is`) |
| **Custom type** (struct + `Error()`) | `*StockError`, `*fs.PathError` | **data** about the problem (`errors.As`) |
| **Custom type + `Unwrap`**    | `*QueryError`, `*PaymentError`  | data **and** the underlying cause |

Start simple: a plain wrapped error is right most of the time. Add a sentinel or a type only when some caller actually needs to **decide** something based on it.

Once exported, sentinels and error types are part of your package's **API**: other code depends on them, so changing them breaks callers.

### **Don't**

- **Don't compare error strings**: `if err.Error() == "not found"` or `strings.Contains(err.Error(), ...)`. Messages change, especially once someone adds context. Use `Is` / `As`.
- **Don't use `panic` for normal errors** (bad input, missing file, network failure). Lesson 24 explains when panic is right: almost never.
- **Don't return a typed nil** as an error (Lesson 21).

## **9. Errors at the boundary**

Inside your program, errors travel up with more and more context. At the **edge** (the HTTP handler, the CLI's `main`), something has to turn them into a response:

- the **user** gets a short, safe message and the right status code
- the **developer** gets the full chain in the logs

You already did this in Lesson 19: `main` turned `errUsage` into exit code 2. In a web API, the same idea becomes HTTP status codes:

| Error                         | HTTP status |
| ----------------------------- | ----------- |
| validation (`FieldError`s)    | 400 Bad Request |
| `ErrNotFound`                 | 404 Not Found |
| `*StockError`                 | 409 Conflict |
| card declined                 | 402 Payment Required |
| temporary outage, retryable   | 503 Service Unavailable |
| **anything else**             | 500 Internal Server Error, with **no details** shown to users |

Never send internal error text (SQL queries, file paths, stack traces) to users. It helps attackers and confuses customers. Log it instead.

## **10. Practical project — Order service with error → HTTP mapping**

A small order service in three layers:

- **Repository**: finds products; returns `ErrNotFound`, wrapped with context
- **Service**: validates the request (`errors.Join` of `FieldError`s), checks stock (`*StockError`), charges a card (`*PaymentError` wrapping the gateway's error, marked `Retryable` for timeouts)
- **HTTP layer** (a preview of Phase 5): `toHTTP` turns any error into a status code and a JSON body using `errors.Is` / `errors.As`

The fake payment gateway fails based on the card number: `...0000` is declined, `...9999` times out, and `...1111` returns an unexpected error.

```go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// =====================================================================
// Errors: the vocabulary of what can go wrong
// =====================================================================

// Sentinel errors: "what kind of problem", no extra data.
var (
	ErrNotFound       = errors.New("not found")
	ErrGatewayTimeout = errors.New("payment gateway timeout")
	ErrCardDeclined   = errors.New("card declined")
)

// FieldError is one invalid input field. Several are combined with errors.Join.
type FieldError struct {
	Field   string
	Message string
}

func (e FieldError) Error() string { return e.Field + " " + e.Message }

// StockError carries data the caller needs to show the user.
type StockError struct {
	SKU       string
	Requested int
	Available int
}

func (e *StockError) Error() string {
	return fmt.Sprintf("not enough stock for %s: requested %d, available %d", e.SKU, e.Requested, e.Available)
}

// PaymentError wraps the gateway's error and says whether retrying may help.
type PaymentError struct {
	OrderID   int
	Retryable bool
	Err       error
}

func (e *PaymentError) Error() string {
	return fmt.Sprintf("payment for order %d: %v", e.OrderID, e.Err)
}

func (e *PaymentError) Unwrap() error { return e.Err }

// =====================================================================
// Repository layer: data access
// =====================================================================

type Product struct {
	SKU   string
	Price int
	Stock int
}

var products = map[string]*Product{
	"LAP-1": {"LAP-1", 75000, 3},
	"MOU-1": {"MOU-1", 800, 0},
	"KEY-1": {"KEY-1", 2500, 10},
}

func getProduct(sku string) (*Product, error) {
	p, ok := products[sku]
	if !ok {
		return nil, fmt.Errorf("product %q: %w", sku, ErrNotFound)
	}
	return p, nil
}

// =====================================================================
// Payment gateway (fake): fails depending on the card number
// =====================================================================

func charge(card string, amount int) error {
	switch {
	case strings.HasSuffix(card, "0000"):
		return ErrCardDeclined
	case strings.HasSuffix(card, "9999"):
		return fmt.Errorf("POST /charges after 30s: %w", ErrGatewayTimeout)
	case strings.HasSuffix(card, "1111"):
		return errors.New("gateway returned invalid JSON")
	}
	return nil
}

// =====================================================================
// Service layer: business rules
// =====================================================================

type OrderRequest struct {
	ID   int
	SKU  string
	Qty  int
	Card string
}

func validate(r OrderRequest) error {
	var errs []error
	if r.SKU == "" {
		errs = append(errs, FieldError{"sku", "is required"})
	}
	if r.Qty < 1 || r.Qty > 10 {
		errs = append(errs, FieldError{"qty", "must be between 1 and 10"})
	}
	if len(r.Card) != 16 {
		errs = append(errs, FieldError{"card", "must have 16 digits"})
	}
	return errors.Join(errs...) // nil when errs is empty
}

func placeOrder(r OrderRequest) (int, error) {
	if err := validate(r); err != nil {
		return 0, err
	}

	p, err := getProduct(r.SKU)
	if err != nil {
		return 0, fmt.Errorf("place order %d: %w", r.ID, err)
	}

	if p.Stock < r.Qty {
		return 0, &StockError{SKU: p.SKU, Requested: r.Qty, Available: p.Stock}
	}

	total := p.Price * r.Qty
	if err := charge(r.Card, total); err != nil {
		return 0, &PaymentError{
			OrderID:   r.ID,
			Retryable: errors.Is(err, ErrGatewayTimeout),
			Err:       err,
		}
	}

	p.Stock -= r.Qty
	return total, nil
}

// =====================================================================
// HTTP layer (preview of Phase 5): turn errors into status + JSON
// =====================================================================

type errorBody struct {
	Error   string            `json:"error"`
	Fields  map[string]string `json:"fields,omitempty"`
	Retry   bool              `json:"retry,omitempty"`
	Details any               `json:"details,omitempty"`
}

// fieldErrors collects every FieldError, including those inside errors.Join.
func fieldErrors(err error) map[string]string {
	fields := map[string]string{}
	var fe FieldError
	if errors.As(err, &fe) {
		fields[fe.Field] = fe.Message
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if errors.As(e, &fe) {
				fields[fe.Field] = fe.Message
			}
		}
	}
	return fields
}

func toHTTP(err error) (int, errorBody) {
	var (
		stockErr *StockError
		payErr   *PaymentError
	)

	switch fields := fieldErrors(err); {
	case len(fields) > 0:
		return 400, errorBody{Error: "invalid request", Fields: fields}

	case errors.Is(err, ErrNotFound):
		return 404, errorBody{Error: "product not found"}

	case errors.As(err, &stockErr):
		return 409, errorBody{
			Error:   "not enough stock",
			Details: map[string]int{"available": stockErr.Available},
		}

	case errors.As(err, &payErr) && payErr.Retryable:
		return 503, errorBody{Error: "payment service unavailable, try again", Retry: true}

	case errors.Is(err, ErrCardDeclined):
		return 402, errorBody{Error: "card declined"}

	default:
		// Unknown error: log the details for developers, show users nothing internal.
		fmt.Println("    [alert] unexpected error, needs a developer")
		return 500, errorBody{Error: "internal error"}
	}
}

func handle(r OrderRequest) {
	total, err := placeOrder(r)
	if err != nil {
		status, body := toHTTP(err)
		js, _ := json.Marshal(body)
		fmt.Printf("order %d → %d %s\n", r.ID, status, js)
		// errors.Join puts each error on its own line; keep logs to one line.
		fmt.Printf("    [log] %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
		return
	}
	fmt.Printf("order %d → 201 {\"total\":%d}\n", r.ID, total)
}

func main() {
	requests := []OrderRequest{
		{1, "LAP-1", 2, "4242424242424242"},
		{2, "", 0, "123"},
		{3, "PHN-1", 1, "4242424242424242"},
		{4, "MOU-1", 1, "4242424242424242"},
		{5, "LAP-1", 2, "4242424242424242"},
		{6, "KEY-1", 1, "4000000000000000"},
		{7, "KEY-1", 1, "4000000000009999"},
		{8, "KEY-1", 1, "4000000000001111"},
		{9, "KEY-1", 3, "4242424242424242"},
	}
	for _, r := range requests {
		handle(r)
	}
}
```

### **Run the project**

```
go run .
```

Output:

```
order 1 → 201 {"total":150000}
order 2 → 400 {"error":"invalid request","fields":{"card":"must have 16 digits","qty":"must be between 1 and 10","sku":"is required"}}
    [log] sku is required; qty must be between 1 and 10; card must have 16 digits
order 3 → 404 {"error":"product not found"}
    [log] place order 3: product "PHN-1": not found
order 4 → 409 {"error":"not enough stock","details":{"available":0}}
    [log] not enough stock for MOU-1: requested 1, available 0
order 5 → 409 {"error":"not enough stock","details":{"available":1}}
    [log] not enough stock for LAP-1: requested 2, available 1
order 6 → 402 {"error":"card declined"}
    [log] payment for order 6: card declined
order 7 → 503 {"error":"payment service unavailable, try again","retry":true}
    [log] payment for order 7: POST /charges after 30s: payment gateway timeout
    [alert] unexpected error, needs a developer
order 8 → 500 {"error":"internal error"}
    [log] payment for order 8: gateway returned invalid JSON
order 9 → 201 {"total":7500}
```

### **What did we practice?**

- **Each layer adds context** with `%w`: order 3's log says `place order 3: product "PHN-1": not found`, but the user only sees `product not found`
- **`errors.Join`** reports all three validation problems in one response (order 2), and the log flattens them to one line
- **`errors.As` with `*StockError`** gives the HTTP layer the `Available` count for the response (orders 4 and 5). Order 5 fails because order 1 already took 2 of the 3 laptops
- **`*PaymentError` wraps the gateway error** (with `Unwrap`), so:
  - `errors.Is(err, ErrCardDeclined)` still finds the cause through it (order 6 → 402)
  - its `Retryable` field, set with `errors.Is(err, ErrGatewayTimeout)`, decides 503 vs 500 (orders 7 and 8)
- **Order 8 hits `default`**: an error nobody planned for becomes a safe `500 internal error` plus an alert, and the real cause stays in the log
- **The order of cases in `toHTTP` matters.** Validation is checked first; a `PaymentError` that is retryable is checked before `ErrCardDeclined`
- `validate` returns `errors.Join(errs...)`, which is `nil` when the request is valid (orders 1 and 9)
- `json:",omitempty"` keeps `fields`, `retry` and `details` out of the JSON when they're empty

In Phase 5 this `toHTTP` function becomes part of a real HTTP server, almost unchanged.

## **11. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| `err == ErrNotFound` on a wrapped error                  | `errors.Is(err, ErrNotFound)` |
| `err.(*StockError)` on a possibly wrapped error          | `errors.As(err, &se)` |
| `errors.As(err, se)` without `&`                         | Pass a pointer: `&se` |
| Wrapping with `%v` when callers need the cause           | `%w` |
| Returning a bare error with no context from deep code    | `fmt.Errorf("doing X: %w", err)` |
| Logging **and** returning the same error at every layer  | Return with context; log once at the top |
| Comparing `err.Error()` strings                          | Sentinels / types with `Is` / `As` |
| `"Failed to open file."` style messages                  | `"open config: ..."`: lowercase, no period, no "failed" |
| Custom wrapper type without `Unwrap()`                   | Add `Unwrap() error` so `Is`/`As` see the cause |
| Sending internal error text to API users                 | Map to safe messages; log the details |
| `x, _ := f()` "because it never fails"                   | Check it, or leave a comment explaining why it's safe |

## **12. Practice exercises**

### **Exercise 1 — Sentinel + wrapping**

Write a `UserStore` with `map[int]string` and `Get(id int) (string, error)` returning `ErrUserNotFound`. Write `GreetUser(id)` that wraps it as `greet user 7: user not found`. In `main`, print `"please register first"` when `errors.Is(err, ErrUserNotFound)`, and the full error otherwise.

### **Exercise 2 — Retry only what's retryable**

Write `type TemporaryError struct { Err error; After time.Duration }` with `Error()` and `Unwrap()`. Write `retry(attempts int, fn func() error) error` that retries **only** when `errors.As` finds a `*TemporaryError` (waiting `After` between tries), and stops immediately on other errors. Test with a fake function that fails twice with a temporary error, then succeeds. (Closures from Lesson 17 make the fake easy.)

### **Exercise 3 — Config validation**

Validate a config struct (`Port`, `DBURL`, `LogLevel`, `Workers`) and return **all** problems with `errors.Join`. Print them as a bullet list. Then check, with `errors.As`, whether the `Port` field specifically was invalid.

### **Exercise 4 — Upgrade the `inv` CLI**

In your Lesson 19 capstone:

1. Add `var ErrProductNotFound` and return it (wrapped) from `AdjustStock` and `Remove`
2. Turn the "only 2 of Desk in stock" error into a `*StockError` type
3. In `main`, map errors to exit codes: usage → 2, not found → 3, stock → 4, anything else → 1. Test them with `echo $?`

### **Exercise 5 — Webhook rejection report**

Finish Lesson 21's bonus properly: give the webhook parser a `*FieldError` type with `Field` and `Reason` (`"missing"`, `"wrong type"`, `"empty"`) and a sentinel `ErrUnknownEvent`. Count rejections by reason using `errors.As` / `errors.Is`, with no string matching.

### **Exercise 6 — Hide or expose?**

Your package uses a third-party SMS library that returns `smslib.ErrQuotaExceeded`. Should your `Notify` function wrap it with `%w` or `%v`? Write down one argument for each, then define your **own** sentinel `ErrNotifyQuota` and return that instead (wrapping the library error with `%v` inside the message). Why does this protect your callers when you switch SMS providers?

### **Bonus — Extend the order service**

1. Add `ErrProductDiscontinued` for a product with a `Discontinued bool` field → HTTP `410 Gone`
2. Make `PaymentError` carry the gateway's `Code string` and include it in the 402 response
3. Write `func statusText(err error) string` that returns a **one-line** user message for every case, and use it for both the CLI and HTTP output

## **Phase 3 progress**

**Interfaces, Error Handling & Generics**

# **4/7**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches ✅
- 22\. Standard Interfaces: `io.Reader` / `io.Writer` ✅
- 23\. Errors as Values ✅
- 24\. Defer, Panic & Recover
- 25\. Generics
- 26\. Interface Design + Phase 3 capstone

Next lesson — **Lesson 24: Defer, Panic & Recover**: how `defer` really works (order, when arguments are evaluated, changing return values), what a panic is, when panicking is acceptable (rarely), and how servers use `recover` so one bad request can't crash everything.
