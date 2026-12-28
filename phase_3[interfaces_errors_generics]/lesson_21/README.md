# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 21: `any`, Type Assertions & Type Switches**

Phase 3

Lesson 21 of 26 (Phase 3: 2 of 7)

Intermediate

In Lesson 20, an interface hid the concrete type: `checkout` only saw a `PaymentMethod`, never a `Card` or a `Wallet`. Usually that's what you want. But sometimes you need to ask the value: **"what are you really?"** or **"can you also do this?"**

This lesson covers:

- `any`: the interface that holds anything
- **Type assertions**: getting the concrete type back out
- **Type switches**: handling several possible types
- **Optional interfaces**: checking for extra behaviour (how `fmt` and `encoding/json` find your `String()` and `MarshalText()` methods)
- **Embedding interfaces** to build bigger ones from small ones
- Two traps: comparing interfaces, and the **nil interface that isn't nil**

TypeScript comparison:

| TypeScript                                         | Go                                     |
| -------------------------------------------------- | -------------------------------------- |
| `unknown`                                          | `any` (you must check before using)    |
| `any` (turns checking off)                          | Nothing like it: Go always checks      |
| `typeof x === "string"`                            | `s, ok := x.(string)`                  |
| `if (x instanceof Rectangle)`                      | `r, ok := x.(Rectangle)`               |
| `if ("sendMany" in n)`                             | `b, ok := n.(BulkSender)`              |
| Discriminated union + `switch (e.type)`            | Type switch: `switch e := x.(type)`    |
| `interface Store extends ReadOnly, Writer {}`      | `type Store interface { ReadOnly; Writer }` |

Careful: Go's `any` is like TypeScript's **`unknown`**, not TypeScript's `any`. You can store anything in it, but you can't *use* it until you check its type.

### **What you'll learn**

- `any` and when (not) to use it
- Type assertions: `x.(T)` and the safe `v, ok := x.(T)` form
- Type switches, including `nil`, `default` and multi-type cases
- Reading untyped JSON (`map[string]any`) safely
- Optional interfaces: "does this value also have method X?"
- `fmt.Stringer` and the pointer-receiver trap
- Embedding interfaces in interfaces, and interfaces in structs
- When comparing interfaces panics
- The nil interface trap

## **1. `any` — the empty interface**

An interface lists methods a type must have. An interface with **no** methods is satisfied by **every** type:

```go
interface{} // the empty interface
any         // the same thing: a built-in alias (Go 1.18+)
```

`any` is an alias (Lesson 16: `type any = interface{}`). Always write `any` in new code.

```go
var box any

box = 42
fmt.Printf("%v %T\n", box, box) // 42 int

box = "hello"
fmt.Printf("%v %T\n", box, box) // hello string

box = []int{1, 2}
fmt.Printf("%v %T\n", box, box) // [1 2] []int
```

You've already used `any`:

- `fmt.Println(a ...any)`: that's how it prints any type
- `map[string]any` for dynamic JSON (Lesson 14)

### **The price of `any`**

```go
var box any = 42
box + 1 // compile error: invalid operation: box + 1 (mismatched types any and int)
```

The compiler only knows "it's something". To use it as an `int`, you must check first. That's what the rest of this lesson is about.

**Use `any` only at the edges** where you truly can't know the type: decoding unknown JSON, printing, generic containers before Go had generics. Inside your own code, use real types or a real interface. If a function takes `any`, the compiler can't help its callers. (Lesson 25 shows how **generics** replace many old uses of `any` with type-safe code.)

## **2. Type assertions**

A **type assertion** gets the concrete value out of an interface:

```go
value.(Type)
```

### **A. The single-value form — panics if wrong**

```go
var s Shape = Rectangle{4, 3}

r := s.(Rectangle)   // OK: s really holds a Rectangle
fmt.Println(r.Width) // 4

c := s.(Circle) // panic!
```

```
panic: interface conversion: main.Shape is main.Rectangle, not main.Circle
```

### **B. The "comma ok" form — safe**

```go
c, ok := s.(Circle)
fmt.Println(c, ok) // {0} false  ← no panic: c is the zero value, ok is false
```

You saw this `v, ok` pattern with maps (Lesson 8). The usual way to write it:

```go
if rect, ok := s.(Rectangle); ok {
	fmt.Println("rectangle with width", rect.Width)
}
```

**Rule:** use the single-value form only when a wrong type means a **bug in your program** (then a panic is right). For anything from outside (user input, JSON, plugins), always use `v, ok`.

```go
var val any = "42"
if n, ok := val.(int); ok {
	fmt.Println("int", n)
} else {
	fmt.Printf("not an int, it's a %T\n", val) // not an int, it's a string
}
```

A type assertion does **not convert**. `"42"` is a string, and `.(int)` won't turn it into `42`. For that you still need `strconv.Atoi` (Lesson 13).

## **3. Type switches**

When there are several possible types, chain them in a **type switch**:

```go
func describe(v any) string {
	switch x := v.(type) {
	case nil:
		return "nothing"
	case int:
		return fmt.Sprintf("int %d (doubled: %d)", x, x*2)
	case string:
		return fmt.Sprintf("string %q with %d letters", x, len(x))
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []string:
		return "list: " + strings.Join(x, ", ")
	case int8, int16, int32, int64:
		return fmt.Sprintf("some other int: %v (%T)", x, x)
	case error:
		return "error: " + x.Error()
	case fmt.Stringer:
		return "stringer: " + x.String()
	default:
		return fmt.Sprintf("unknown type %T", x)
	}
}
```

```go
values := []any{nil, 7, "Go", true, []string{"a", "b"}, int64(9), errors.New("boom"), Money(150050), 3.14}
for _, v := range values {
	fmt.Println(describe(v))
}
```

```
nothing
int 7 (doubled: 14)
string "Go" with 2 letters
yes
list: a, b
some other int: 9 (int64)
error: boom
stringer: ৳1500.50
unknown type float64
```

How it works:

- `v.(type)` is only allowed inside a `switch`
- `x` has a **different type in each case**: an `int` in `case int` (so `x*2` works), a `string` in `case string`
- In a case with **several types** (`case int8, int16, ...`), Go can't pick one, so `x` stays `any`
- `case nil` matches an empty interface
- A case can be an **interface** (`error`, `fmt.Stringer`): it matches any value that has those methods
- Cases are checked **top to bottom**, and the first match wins. `Money` is an `int64` underneath, but its type is `Money`, so it skips `case int64` and matches `fmt.Stringer`. Put specific types before broad interfaces

## **4. Reading untyped JSON safely**

In Lesson 14 you decoded JSON into `map[string]any`. Now you can read it properly. What types does `encoding/json` actually produce?

```go
var data map[string]any
json.Unmarshal([]byte(`{"id": 7, "name": "Laptop", "tags": ["a","b"],
	"price": {"amount": 75000, "currency": "BDT"}, "active": true, "discount": null}`), &data)

for _, k := range []string{"id", "name", "tags", "price", "active", "discount"} {
	fmt.Printf("%-8s %T\n", k, data[k])
}
```

```
id       float64
name     string
tags     []interface {}
price    map[string]interface {}
active   bool
discount <nil>
```

| JSON          | Go type inside `any`  |
| ------------- | --------------------- |
| number        | **`float64`**, always, even for `7` |
| string        | `string`              |
| true/false    | `bool`                |
| array         | `[]any`               |
| object        | `map[string]any`      |
| null          | `nil`                 |

The number rule surprises everyone:

```go
id, ok := data["id"].(int)
fmt.Println(id, ok) // 0 false  ← it's not an int!

idf, ok := data["id"].(float64)
fmt.Println(int(idf), ok) // 7 true

if price, ok := data["price"].(map[string]any); ok { // nested object
	fmt.Println(price["currency"]) // BDT
}
```

The project in Section 10 turns this into safe helper functions. Even so, when you **know** the shape of the JSON, decode into a struct (Lesson 14). It's shorter and type-safe. `map[string]any` is for JSON whose shape you can't know in advance.

## **5. Optional interfaces — "can you also do this?"**

You can assert to an **interface** too. This asks: "does the value inside **also** have these methods?"

```go
type Notifier interface {
	Send(to, msg string) error
}

// BulkSender is an optional, faster way to send to many people.
type BulkSender interface {
	SendMany(to []string, msg string) error
}

type Email struct{}

func (Email) Send(to, msg string) error {
	fmt.Println("email →", to)
	return nil
}

func (Email) SendMany(to []string, msg string) error {
	fmt.Println("email bulk →", strings.Join(to, ", "))
	return nil
}

type SMS struct{}

func (SMS) Send(to, msg string) error {
	fmt.Println("sms →", to)
	return nil
}
```

```go
func broadcast(n Notifier, to []string, msg string) {
	if bulk, ok := n.(BulkSender); ok { // has SendMany too? use it
		bulk.SendMany(to, msg)
		return
	}
	for _, t := range to { // otherwise, one by one
		n.Send(t, msg)
	}
}

broadcast(Email{}, []string{"a@x.com", "b@x.com"}, "sale!")
broadcast(SMS{}, []string{"017", "018"}, "sale!")
```

```
email bulk → a@x.com, b@x.com
sms → 017
sms → 018
```

`broadcast` only **requires** `Send`, but uses `SendMany` when it's available. Types that don't have it still work.

**This is how the standard library finds your methods:**

- `fmt.Println(x)` checks `x.(fmt.Stringer)`, and if `ok`, calls `String()`. That's why `Money` printed as `৳1500.50` in Lesson 16
- `json.Marshal(x)` checks for `json.Marshaler` and `encoding.TextMarshaler`, which is why `MarshalText` changed your `OrderStatus` JSON
- `fmt` also checks for `error` first: a type with an `Error()` method prints using it
- `io.Copy` (Lesson 22) checks whether the source has a faster `WriteTo` method

## **6. `fmt.Stringer` and the pointer-receiver trap**

```go
type Stringer interface {
	String() string
}
```

Implement it, and `fmt` uses it for `%v`, `%s` and `Println`. `%d` still shows the number:

```go
m := Money(150050)
fmt.Println(m)                    // ৳1500.50
fmt.Printf("%v %s %d\n", m, m, m) // ৳1500.50 ৳1500.50 150050
```

Now the trap. If `String()` has a **pointer** receiver:

```go
type Temp struct{ C float64 }

func (t *Temp) String() string { return fmt.Sprintf("%.1f°C", t.C) }

t := Temp{36.6}
fmt.Println(t, &t) // {36.6} 36.6°C
```

Printing the **value** `t` ignores `String()`! Lesson 20's method-set rule: a `Temp` value does not have pointer-receiver methods, so `t.(fmt.Stringer)` fails inside `fmt`. Only `&t` has it.

**Rule:** give `String()` a **value receiver** (it only reads), so it works for both `t` and `&t`.

## **7. Embedding interfaces**

### **A. Interfaces inside interfaces**

Build bigger interfaces from small ones by listing them:

```go
type ReadOnly interface {
	Get(key string) (string, bool)
}

type Writer interface {
	Set(key, value string)
}

type Store interface {
	ReadOnly // all of ReadOnly's methods
	Writer   // plus all of Writer's
}
```

`Store` has both `Get` and `Set`. A type satisfies `Store` if it has both:

```go
type MemStore struct{ data map[string]string }

func (m *MemStore) Get(k string) (string, bool) { v, ok := m.data[k]; return v, ok }
func (m *MemStore) Set(k, v string)             { m.data[k] = v }

func show(r ReadOnly, key string) {
	v, ok := r.Get(key)
	fmt.Println(key, "=", v, ok)
}

var store Store = &MemStore{data: map[string]string{}}
store.Set("theme", "dark")
show(store, "theme") // theme = dark true
```

Notice `show(store, ...)` works: a `Store` **is** a `ReadOnly` too, because it has every `ReadOnly` method. A function that only reads should ask for `ReadOnly`. Then the caller knows it can't change anything.

The standard library does this all the time:

```go
type ReadWriter interface {
	Reader
	Writer
}
```

That's `io.ReadWriter`, from `io.Reader` + `io.Writer` (next lesson).

### **B. An interface inside a struct — "wrap and change one method"**

You can also embed an interface in a **struct**. The struct gets all the interface's methods, forwarded to whatever value you put inside. Then you override only what you want:

```go
type loudNotifier struct {
	Notifier // any Notifier; its methods are promoted
}

func (l loudNotifier) Send(to, msg string) error {
	return l.Notifier.Send(to, strings.ToUpper(msg)) // change the message, then forward
}

loud := loudNotifier{SMS{}}
loud.Send("019", "hello") // sms → 019 (with message "HELLO")
```

This is the **decorator** pattern again (Lesson 17's middleware, Lesson 20's Exercise 4), with very little code. With a bigger interface, you'd override one method and get the rest for free.

**But watch out:** the wrapper only has the methods of `Notifier`. The optional `SendMany` of the value inside is **hidden**:

```go
broadcast(loudNotifier{Email{}}, []string{"c@x.com"}, "x")
// email → c@x.com   ← one by one: the bulk path was lost
```

`loudNotifier` has no `SendMany` method, so `n.(BulkSender)` fails, even though the `Email` inside has one. Real Go code hits this with HTTP middleware: wrapping a `http.ResponseWriter` can hide optional methods like `http.Flusher`. Remember it when optional features "stop working" after wrapping.

## **8. Comparing interface values**

Two interface values are equal when they hold the **same type** and **equal values**:

```go
var a1 any = 5
var a2 any = 5
var a3 any = int64(5)
fmt.Println(a1 == a2, a1 == a3) // true false  ← int(5) and int64(5) are different types

var sh1 Shape = Rectangle{1, 2}
var sh2 Shape = Rectangle{1, 2}
fmt.Println(sh1 == sh2) // true
```

But if the type inside **can't be compared** (slices, maps, functions), `==` compiles and then **panics** at runtime:

```go
var x any = []int{1}
var y any = []int{1}
fmt.Println(x == y)
// panic: runtime error: comparing uncomparable type []int
```

Same if such a value is used as a key in a `map[any]...`. Avoid comparing `any` values unless you know what's inside.

## **9. The nil interface trap**

This is the most famous Go gotcha. Read it slowly.

Recall Lesson 20: an interface holds **(type, value)**. An interface is `nil` only when **both** are empty.

```go
type ValidationError struct{ Field string }

func (e *ValidationError) Error() string { return "invalid " + e.Field }

func validateBad(name string) error {
	var verr *ValidationError // a nil POINTER
	if name == "" {
		verr = &ValidationError{Field: "name"}
	}
	return verr // ← the bug
}
```

```go
err := validateBad("Rahim") // valid name, so verr is a nil pointer
fmt.Println(err == nil)      // false  ← !!!
fmt.Printf("%T %v\n", err, err) // *main.ValidationError <nil>
```

What happened:

```
returning a nil *ValidationError as an error:

 error interface value
┌───────────────────────────────┐
│ type:  *main.ValidationError  │  ← NOT empty
│ value: nil                    │
└───────────────────────────────┘
          ≠ nil interface
```

The interface has a **type** (`*ValidationError`), so it isn't `nil`, even though the pointer inside is. The caller's `if err != nil` is true, and a valid name is reported as an error. `go vet` doesn't catch this.

**The fix: return `nil` directly when there's no error**, never a typed nil variable:

```go
func validateGood(name string) error {
	if name == "" {
		return &ValidationError{Field: "name"}
	}
	return nil // a real nil interface
}

fmt.Println(validateGood("Rahim") == nil) // true
fmt.Println(validateGood(""))             // invalid name
```

**Rules that prevent it:**

- A function that returns an error should have return type **`error`** (the interface), and should `return nil` literally for success
- Don't keep a concrete-type error variable (`var verr *ValidationError`) and return it as `error`
- The same applies to any interface: returning a nil `*Wallet` as a `PaymentMethod` gives a non-nil interface

You'll meet this again in Lesson 23 when you build custom error types.

## **10. Practical project — Webhook event processor**

Payment gateways, couriers and other services send **webhooks**: JSON messages saying "something happened". You can't fully trust their format: numbers sometimes arrive as strings, fields go missing, new event types appear.

This processor:

1. Decodes each webhook into an envelope with untyped `data` (`map[string]any`)
2. Reads fields safely with **type switches** (`getString`, `getInt`)
3. Turns valid webhooks into **typed events** behind an `Event` interface
4. Handles each event with a **type switch on concrete types**
5. Writes an audit line only for events that implement the **optional** `Auditable` interface

```go
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// ===== Money =====

type Money int64 // paisa

func (m Money) String() string { return fmt.Sprintf("৳%d.%02d", m/100, m%100) }

// ===== Typed events =====

// Event is what every webhook event becomes after parsing.
type Event interface {
	Kind() string
}

// Auditable is OPTIONAL: only some events have an audit line.
type Auditable interface {
	AuditLine() string
}

type OrderPaid struct {
	OrderID int
	Amount  Money
	Method  string
}

type OrderShipped struct {
	OrderID  int
	Courier  string
	Tracking string
}

type CustomerCreated struct {
	Name  string
	Email string
}

func (OrderPaid) Kind() string       { return "order.paid" }
func (OrderShipped) Kind() string    { return "order.shipped" }
func (CustomerCreated) Kind() string { return "customer.created" }

func (e OrderPaid) AuditLine() string {
	return fmt.Sprintf("payment of %v for order #%d via %s", e.Amount, e.OrderID, e.Method)
}

func (e CustomerCreated) AuditLine() string {
	return "new customer " + e.Email
}

var (
	_ Event     = OrderPaid{}
	_ Event     = OrderShipped{}
	_ Event     = CustomerCreated{}
	_ Auditable = OrderPaid{}
	_ Auditable = CustomerCreated{}
)

// ===== Reading untyped JSON safely (type switches) =====

func getString(data map[string]any, key string) (string, error) {
	switch v := data[key].(type) {
	case string:
		if v == "" {
			return "", fmt.Errorf("%q is empty", key)
		}
		return v, nil
	case nil:
		return "", fmt.Errorf("%q is missing", key)
	default:
		return "", fmt.Errorf("%q must be a string, got %T", key, v)
	}
}

// getInt accepts 1001 and "1001": some senders put numbers in quotes.
func getInt(data map[string]any, key string) (int, error) {
	switch v := data[key].(type) {
	case float64: // encoding/json decodes every JSON number into float64
		if v != math.Trunc(v) {
			return 0, fmt.Errorf("%q must be a whole number, got %v", key, v)
		}
		return int(v), nil
	case string:
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, fmt.Errorf("%q must be a number, got %q", key, v)
		}
		return n, nil
	case nil:
		return 0, fmt.Errorf("%q is missing", key)
	default:
		return 0, fmt.Errorf("%q must be a number, got %T", key, v)
	}
}

// ===== Parsing: raw JSON → typed Event =====

type envelope struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

func parseEvent(raw string) (Event, error) {
	var env envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return nil, fmt.Errorf("bad JSON: %v", err)
	}

	switch env.Type {
	case "order.paid":
		id, err := getInt(env.Data, "order_id")
		if err != nil {
			return nil, err
		}
		paisa, err := getInt(env.Data, "amount_paisa")
		if err != nil {
			return nil, err
		}
		method, err := getString(env.Data, "method")
		if err != nil {
			return nil, err
		}
		return OrderPaid{OrderID: id, Amount: Money(paisa), Method: method}, nil

	case "order.shipped":
		id, err := getInt(env.Data, "order_id")
		if err != nil {
			return nil, err
		}
		courier, err := getString(env.Data, "courier")
		if err != nil {
			return nil, err
		}
		tracking, err := getString(env.Data, "tracking")
		if err != nil {
			return nil, err
		}
		return OrderShipped{OrderID: id, Courier: courier, Tracking: tracking}, nil

	case "customer.created":
		name, err := getString(env.Data, "name")
		if err != nil {
			return nil, err
		}
		email, err := getString(env.Data, "email")
		if err != nil {
			return nil, err
		}
		return CustomerCreated{Name: name, Email: email}, nil

	default:
		return nil, fmt.Errorf("unknown event type %q", env.Type)
	}
}

// ===== Handling: typed Event → action (type switch on concrete types) =====

func handle(e Event) {
	switch ev := e.(type) {
	case OrderPaid:
		fmt.Printf("  → mark order #%d as paid (%v)\n", ev.OrderID, ev.Amount)
	case OrderShipped:
		fmt.Printf("  → email customer: order #%d is on its way with %s (%s)\n", ev.OrderID, ev.Courier, ev.Tracking)
	case CustomerCreated:
		fmt.Printf("  → send welcome email to %s <%s>\n", ev.Name, ev.Email)
	default:
		fmt.Printf("  → no handler for %s\n", e.Kind())
	}
}

func main() {
	webhooks := []string{
		`{"type":"customer.created","data":{"name":"Rahim","email":"rahim@example.com"}}`,
		`{"type":"order.paid","data":{"order_id":1001,"amount_paisa":7687500,"method":"card"}}`,
		`{"type":"order.shipped","data":{"order_id":"1001","courier":"Pathao","tracking":"PTH-88231"}}`,
		`{"type":"order.paid","data":{"order_id":1002,"amount_paisa":"lots","method":"wallet"}}`,
		`{"type":"order.paid","data":{"order_id":10.5,"amount_paisa":100,"method":"cash"}}`,
		`{"type":"order.shipped","data":{"order_id":1003,"courier":"RedX"}}`,
		`{"type":"order.refunded","data":{"order_id":1001}}`,
		`{"type":"customer.created","data":{"name":"Nadia","email":42}}`,
		`not json at all`,
	}

	var audit []string
	failed := 0

	for i, raw := range webhooks {
		event, err := parseEvent(raw)
		if err != nil {
			fmt.Printf("#%d rejected: %v\n", i+1, err)
			failed++
			continue
		}

		fmt.Printf("#%d %s\n", i+1, event.Kind())
		handle(event)

		// Optional behaviour: only some events can be audited.
		if a, ok := event.(Auditable); ok {
			audit = append(audit, a.AuditLine())
		}
	}

	fmt.Printf("\nprocessed %d, rejected %d\n", len(webhooks)-failed, failed)
	fmt.Println("audit log:")
	for _, line := range audit {
		fmt.Println("  -", line)
	}
}
```

### **Run the project**

```
go run .
```

Output:

```
#1 customer.created
  → send welcome email to Rahim <rahim@example.com>
#2 order.paid
  → mark order #1001 as paid (৳76875.00)
#3 order.shipped
  → email customer: order #1001 is on its way with Pathao (PTH-88231)
#4 rejected: "amount_paisa" must be a number, got "lots"
#5 rejected: "order_id" must be a whole number, got 10.5
#6 rejected: "tracking" is missing
#7 rejected: unknown event type "order.refunded"
#8 rejected: "email" must be a string, got float64
#9 rejected: bad JSON: invalid character 'o' in literal null (expecting 'u')

processed 3, rejected 6
audit log:
  - new customer rahim@example.com
  - payment of ৳76875.00 for order #1001 via card
```

### **What did we practice?**

- **Type switches on `any`** in `getString` / `getInt`: every possible JSON type is handled, and nothing can panic
- `getInt` accepts both `1001` and `"1001"` (webhook #3), but rejects `10.5` and `"lots"` with clear messages
- `float64` for JSON numbers (Section 4), and `math.Trunc` to reject fractions
- **`case nil`** detects missing fields: a missing map key gives a nil `any`
- `parseEvent` returns the **`Event` interface**, and `return nil, err` returns a real nil interface (Section 9)
- **Type switch on concrete types** in `handle`: each case gets the full struct (`ev.Courier`, `ev.Tracking`)
- **Optional interface**: `OrderShipped` has no `AuditLine`, so `event.(Auditable)` is `false` and it's skipped, with no special case
- Webhook #9 shows that `json.Unmarshal` errors are passed on with context (`bad JSON: ...`)

The flow **untyped at the edge → typed inside** is the most important design idea here. Check and convert `any` once, where data enters. The rest of the program then works with real types, and the compiler protects it.

## **11. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| `x.(T)` on outside data → panic                          | Use `v, ok := x.(T)` or a type switch |
| Expecting `.(int)` to convert `"42"` or `42.0`           | Assertions don't convert; use `strconv` or `int(f)` |
| `.(int)` on a JSON number                                | JSON numbers are `float64` in `any` |
| Using `any` everywhere "to be flexible"                  | Real types or small interfaces; check `any` once at the edge |
| A broad case (`fmt.Stringer`, `error`) before a specific type | Specific cases first; the first match wins |
| `String()` with a pointer receiver, printing a value     | Value receiver for `String()` |
| Returning a typed nil pointer as an `error` / interface  | `return nil` literally |
| `==` on `any` holding slices or maps                     | Compare the concrete values yourself, e.g. `slices.Equal` |
| Wrapping a value hides its optional methods              | Know which optional interfaces matter, and forward them if needed |

## **12. Practice exercises**

### **Exercise 1 — Safe config reader**

Config arrives as `map[string]any` (decoded from JSON). Write:

- `getBool(cfg, key string, def bool) bool`: accepts `true`/`false` **and** the strings `"true"`, `"yes"`, `"1"`; returns `def` when missing
- `getDuration(cfg, key string) (time.Duration, error)`: accepts a number of seconds (`30`) or a string (`"1m30s"`, use `time.ParseDuration`)

Test with `{"debug": "yes", "timeout": 30, "retry": "1m30s", "port": true}`.

### **Exercise 2 — Pretty printer**

Write `func pretty(v any, indent int)` that prints any decoded JSON (`map[string]any`, `[]any`, strings, numbers, bools, null) as an indented tree. You'll need **recursion**: call `pretty` again for nested maps and slices. Sort map keys (Lesson 18) so the output is stable.

### **Exercise 3 — Shapes with an optional interface**

Using Lesson 20's `Shape`, add an optional `type Scaler interface { Scale(factor float64) }`. Implement it on `*Rectangle` but **not** on `Circle`. Write `scaleAll(shapes []Shape, f float64) (scaled, skipped int)`. Why must the slice hold `&Rectangle{...}` for scaling to work?

### **Exercise 4 — Find the nil trap**

This function has the nil interface bug. Find it, explain it with the (type, value) diagram, and fix it:

```go
type NotFoundError struct{ ID int }

func (e *NotFoundError) Error() string { return fmt.Sprintf("product %d not found", e.ID) }

func findProduct(id int) (string, error) {
	var nf *NotFoundError
	products := map[int]string{1: "Laptop", 2: "Mouse"}
	name, ok := products[id]
	if !ok {
		nf = &NotFoundError{ID: id}
	}
	return name, nf
}
```

### **Exercise 5 — Read-only view**

Using `ReadOnly`, `Writer` and `Store` from Section 7, write `func report(r ReadOnly)` and pass it your `*MemStore`. Inside `report`, try calling `r.Set(...)`: what does the compiler say? Then try `r.(Store).Set(...)`. It works. What does that tell you about how much protection a smaller interface really gives?

### **Exercise 6 — Wrapper that keeps the optional method**

Fix Section 7B's problem: write `loudBulk` that wraps a `Notifier` **and** implements `SendMany`. If the inner value is a `BulkSender`, forward to its `SendMany` (uppercased); otherwise loop over `Send`. Check that `broadcast(loudBulk{Email{}}, ...)` uses the bulk path again.

### **Bonus — Extend the webhook processor**

1. Add `order.refunded` with `order_id`, `amount_paisa` and an optional `reason`. If `reason` is missing, use `"no reason given"`; if it's present but not a string, reject the event. Make it `Auditable`.
2. Add `getStringSlice(data, key) ([]string, error)` for a `"tags": ["vip", "gift"]` field (remember: JSON arrays arrive as `[]any`).
3. Count rejected webhooks **by reason category** (missing field, wrong type, unknown event, bad JSON) in a `map[string]int`. Hint: you'll find this awkward with plain error strings. Lesson 23 shows the proper way, with custom error types and `errors.As`.

## **Phase 3 progress**

**Interfaces, Error Handling & Generics**

# **2/7**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches ✅
- 22\. Standard Interfaces: `io.Reader` / `io.Writer`
- 23\. Errors as Values
- 24\. Defer, Panic & Recover
- 25\. Generics
- 26\. Interface Design + Phase 3 capstone

Next lesson — **Lesson 22: Standard Interfaces: `io.Reader` / `io.Writer`**: the two most important interfaces in Go. Files, network connections, HTTP bodies, buffers, compressors and hashes all share them, so code you write once works with every one of them.
