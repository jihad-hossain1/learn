# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 20: Interfaces Basics**

Phase 3

Lesson 20 of 26 (Phase 3: 1 of 7)

Intermediate

Welcome to Phase 3. In Phase 2 you built real programs, but every function worked with **one concrete type**: `checkout` took a `Card`, `printTable` took `[]Product`. In real backends, the same code must work with many types: pay by card **or** wallet, save to a file **or** a database, send email **or** SMS.

**Interfaces** make that possible. They are the most important idea in Go's design. In this phase you'll see that `fmt`, `encoding/json`, `io`, `net/http`, `errors` and `sort` are all built around small interfaces.

You have already used interfaces without knowing it:

- `String()` on `Money` made `fmt.Println` print `৳1500.50` (Lesson 16): that is the `fmt.Stringer` interface
- `MarshalText` on `OrderStatus` changed its JSON (Lesson 16): `encoding.TextMarshaler`
- `fmt.Fprintln(os.Stderr, ...)` and `run(args, out io.Writer)` (Lesson 19): `io.Writer`

This lesson explains how all of that works.

TypeScript comparison:

| TypeScript                                       | Go                                       |
| ------------------------------------------------ | ---------------------------------------- |
| `interface Shape { area(): number }`             | `type Shape interface { Area() float64 }` |
| `class Circle implements Shape` (optional)       | Nothing: Circle just needs the methods   |
| Structural typing: matching shape is enough      | Same idea: matching **methods** are enough |
| Interfaces can describe fields (`name: string`)  | Interfaces describe **only methods**     |
| NestJS: inject a service by interface/token      | Pass any value that has the methods      |

TypeScript and Go both check the *shape*, not the name. The big difference: a Go interface describes **behaviour** (methods), never data (fields).

### **What you'll learn**

- What an interface is and how to define one
- Implicit implementation: no `implements` keyword
- Writing functions that accept interfaces
- Slices of different types behind one interface
- What an interface value holds: a type and a value
- The compiler errors you'll see, and how to read them
- Value receivers vs pointer receivers (method sets)
- Compile-time checks: `var _ Shape = Rectangle{}`
- One type, many interfaces; small interfaces and `-er` names
- Interface or function type?

## **1. The problem interfaces solve**

Imagine sending an "order shipped" message. Without interfaces, you need one function per sender:

```go
func notifyByEmail(e EmailSender, customer string, orderID int) { ... }
func notifyBySMS(s SMSSender, customer string, orderID int)     { ... }
func notifyByConsole(c ConsoleSender, customer string, orderID int) { ... }
```

Three copies of the same logic. Add WhatsApp, and you need a fourth. Every caller must know which one to call.

What all senders have in common is **behaviour**: each one can `Send(to, message)`. An interface lets you write the logic **once**, for "anything that can send".

## **2. Defining and implementing an interface**

An interface is a **list of method signatures**:

```go
type Shape interface {
	Area() float64
	Perimeter() float64
}
```

Any type that has **all** of these methods, with exactly these signatures, **is** a `Shape`. You don't declare it anywhere:

```go
type Rectangle struct{ Width, Height float64 }
type Circle struct{ Radius float64 }

func (r Rectangle) Area() float64      { return r.Width * r.Height }
func (r Rectangle) Perimeter() float64 { return 2 * (r.Width + r.Height) }

func (c Circle) Area() float64      { return math.Pi * c.Radius * c.Radius }
func (c Circle) Perimeter() float64 { return 2 * math.Pi * c.Radius }
```

There is no `implements Shape` anywhere. `Rectangle` and `Circle` have the two methods, so they satisfy `Shape`. This is called **implicit implementation**.

Now write a function that takes a `Shape`:

```go
func describe(s Shape) {
	fmt.Printf("%T area=%.2f perimeter=%.2f\n", s, s.Area(), s.Perimeter())
}

describe(Rectangle{Width: 4, Height: 3})
describe(Circle{Radius: 2})
```

```
main.Rectangle area=12.00 perimeter=14.00
main.Circle area=12.57 perimeter=12.57
```

`describe` doesn't know about rectangles or circles. It only knows "this thing has `Area()` and `Perimeter()`". Calling the method runs the right version for the real type. This is **polymorphism**.

### **Why implicit is powerful**

Because types don't name the interfaces they satisfy:

- A type can satisfy an interface written **later**, in a different package, by someone else
- You can define an interface for types you **don't own**, including standard library types
- The **user** of the behaviour defines the interface, not the provider (more in Lesson 26)

In Java or C#, `os.File` would have to declare every interface it supports. In Go, `*os.File` simply has `Read` and `Write` methods, so it works with every function that wants a reader or writer, including ones written years later.

## **3. Slices of interfaces**

A `[]Shape` can hold different types side by side:

```go
func totalArea(shapes []Shape) float64 {
	total := 0.0
	for _, s := range shapes {
		total += s.Area()
	}
	return total
}

shapes := []Shape{
	Rectangle{4, 3},
	Circle{2},
	Rectangle{1, 1},
}
fmt.Printf("total area: %.2f\n", totalArea(shapes)) // total area: 25.57
```

Without interfaces you'd need `[]Rectangle` and `[]Circle` and two loops.

## **4. Back to the notifier**

```go
type Notifier interface {
	Send(to, message string) error
}

type EmailSender struct{ From string }
type SMSSender struct{ Gateway string }
type ConsoleSender struct{}

func (e EmailSender) Send(to, msg string) error {
	fmt.Printf("[email from %s] to %s: %s\n", e.From, to, msg)
	return nil
}

func (s SMSSender) Send(to, msg string) error {
	if len(msg) > 160 {
		return fmt.Errorf("sms too long: %d characters", len(msg))
	}
	fmt.Printf("[sms via %s] to %s: %s\n", s.Gateway, to, msg)
	return nil
}

func (ConsoleSender) Send(to, msg string) error {
	fmt.Printf("[console] to %s: %s\n", to, msg)
	return nil
}
```

Now **one** function works with all of them:

```go
func notifyOrderShipped(n Notifier, customer string, orderID int) error {
	return n.Send(customer, fmt.Sprintf("Your order #%d has shipped!", orderID))
}

senders := []Notifier{
	EmailSender{From: "shop@example.com"},
	SMSSender{Gateway: "ssl-wireless"},
	ConsoleSender{},
}
for _, n := range senders {
	if err := notifyOrderShipped(n, "rahim", 1001); err != nil {
		fmt.Println("failed:", err)
	}
}
```

```
[email from shop@example.com] to rahim: Your order #1001 has shipped!
[sms via ssl-wireless] to rahim: Your order #1001 has shipped!
[console] to rahim: Your order #1001 has shipped!
```

Notice `ConsoleSender`: it has **no fields** and its receiver has no name (`func (ConsoleSender) Send`). That's fine. A type with no data can still have behaviour. `ConsoleSender` is perfect for local development and tests: the rest of the program can't tell it apart from a real sender. Phase 7 uses exactly this trick to test code without sending real emails.

## **5. What is inside an interface value?**

An interface variable holds **two things**:

```
var s Shape = Rectangle{4, 3}

 interface value
┌─────────────────────────┐
│ type:  main.Rectangle   │
│ value: {4 3}            │
└─────────────────────────┘
```

```go
var s Shape
fmt.Printf("%v %T %v\n", s, s, s == nil) // <nil> <nil> true

s = Rectangle{4, 3}
fmt.Printf("%v %T\n", s, s) // {4 3} main.Rectangle

s = Circle{2}
fmt.Printf("%v %T\n", s, s) // {2} main.Circle
```

- The **zero value** of an interface is `nil`: no type, no value
- `%T` shows the **real type** stored inside (the *dynamic type*)
- The same variable can hold different types at different times

Calling a method on a nil interface crashes, because there's no type to find the method on:

```go
var s Shape
s.Area() // panic: runtime error: invalid memory address or nil pointer dereference
```

### **An interface holds a copy**

When you put a struct value into an interface, Go **copies** it:

```go
r := Rectangle{Width: 4, Height: 3}
var s Shape = r
r.Width = 100

fmt.Println(s.Area(), r.Area()) // 12 300
```

`s` still has the old `{4 3}`. If you want the interface to see changes, store a **pointer** (`&r`). That leads to the most important rule in this lesson.

> Lesson 21 covers how to get the concrete value back out of an interface (type assertions and type switches), and a famous trap where an interface is **not** `nil` even though the pointer inside it is.

## **6. Value receivers vs pointer receivers**

Here is a counter with a **pointer receiver** on `Increment` (it must change the struct, Lesson 10):

```go
type Counter interface {
	Increment()
	Value() int
}

type ClickCounter struct{ count int }

func (c *ClickCounter) Increment() { c.count++ }
func (c ClickCounter) Value() int  { return c.count }
```

Try to use a `ClickCounter` value as a `Counter`:

```go
var c Counter = ClickCounter{}
```

```
cannot use ClickCounter{} (value of struct type ClickCounter) as Counter value in variable declaration:
ClickCounter does not implement Counter (method Increment has pointer receiver)
```

A **pointer** works:

```go
cc := &ClickCounter{}
var counter Counter = cc
counter.Increment()
counter.Increment()
fmt.Println(counter.Value(), cc.count) // 2 2
```

### **The rule (method sets)**

| Methods declared with...  | `T` value satisfies the interface? | `*T` pointer satisfies it? |
| ------------------------- | ---------------------------------- | -------------------------- |
| all value receivers `(t T)` | Yes                              | Yes                        |
| any pointer receiver `(t *T)` | **No**                         | Yes                        |

**Why?** Section 5: an interface holds a **copy**. If Go let you put a `ClickCounter` value inside a `Counter`, `Increment` would change that hidden copy and your original would never change. Go refuses, instead of letting you write that bug.

### **The bug Go can't catch for you**

If you use **value receivers** on a method that should change state, everything compiles, but the change is lost:

```go
type Payer interface{ Pay(amount int) }

type Wallet struct{ Balance int }

func (w Wallet) Pay(amount int) { w.Balance -= amount } // value receiver: changes a copy

w := Wallet{Balance: 5000}
var p Payer = w
p.Pay(2000)
p.Pay(2000)
fmt.Println(w.Balance) // 5000  ← money never left the wallet!
```

`go vet` gives no warning here. Use this rule:

- The type **holds state that methods change** (balance, counter, cache, DB connection) → **pointer receivers**, and pass `&value`
- The type is **small and doesn't change** (`Rectangle`, `Money`, `Card` details) → value receivers are fine
- **Don't mix** them on one type without a reason. If one method needs a pointer, usually make them all pointers

## **7. Compile-time checks**

Implicit implementation has one downside: if you rename a method by mistake, the type quietly **stops** satisfying the interface, and you only find out where it's used. Add a one-line check next to the type:

```go
var _ Shape = Rectangle{}            // value type
var _ Counter = (*ClickCounter)(nil) // pointer type (nil pointer: costs nothing)
```

- `var _` declares a variable and throws it away. It exists only so the compiler checks the assignment
- `(*ClickCounter)(nil)` is a nil pointer of type `*ClickCounter`; no object is created

If `Rectangle` loses a method, the build fails **right here**, with a clear message. You'll see this line in many professional Go codebases.

### **Reading the error messages**

Missing method:

```
Product does not implement Shape (missing method Perimeter)
```

Right name, wrong signature:

```
Square does not implement Shape (wrong type for method Perimeter)
		have Perimeter() int
		want Perimeter() float64
```

Pointer receiver (Section 6):

```
ClickCounter does not implement Counter (method Increment has pointer receiver)
```

The fix for the last one is almost always: use `&value` instead of `value`.

## **8. One type, many interfaces**

A type can satisfy any number of interfaces at once. Small interfaces make that natural:

```go
type Pricer interface{ Price() int }
type Describer interface{ Describe() string }

type Book struct {
	Title  string
	Author string
	Cost   int
}

func (b Book) Price() int       { return b.Cost }
func (b Book) Describe() string { return b.Title + " by " + b.Author }

type Course struct {
	Name  string
	Hours int
}

func (c Course) Price() int       { return c.Hours * 500 }
func (c Course) Describe() string { return fmt.Sprintf("%s (%d hours)", c.Name, c.Hours) }
```

```go
func cartTotal(items []Pricer) int {
	total := 0
	for _, it := range items {
		total += it.Price()
	}
	return total
}

func printCatalog(items []Describer) {
	for _, it := range items {
		fmt.Println(" -", it.Describe())
	}
}

book := Book{"The Go Programming Language", "Donovan & Kernighan", 4200}
course := Course{"Go Backend", 20}

fmt.Println(cartTotal([]Pricer{book, course})) // 14200
printCatalog([]Describer{book, course})
```

```
14200
 - The Go Programming Language by Donovan & Kernighan
 - Go Backend (20 hours)
```

`cartTotal` asks for **only what it needs** (`Price`). It would also accept a type that has a price but no description. That's why Go prefers **small interfaces**, often with one method.

### **Naming convention**

One-method interfaces are named after the method plus **-er**:

| Interface        | Method                         | Package     |
| ---------------- | ------------------------------ | ----------- |
| `fmt.Stringer`   | `String() string`              | `fmt`       |
| `io.Reader`      | `Read(p []byte) (int, error)`  | `io`        |
| `io.Writer`      | `Write(p []byte) (int, error)` | `io`        |
| `error`          | `Error() string`               | built in    |
| `http.Handler`   | `ServeHTTP(w, r)`              | `net/http`  |

Yes, `error` is an interface: any type with an `Error() string` method is an error. Lesson 23 builds on this.

## **9. Interface or function type?**

In Lesson 17 you used **function types** (`type ProductFilter func(Product) bool`) for "pluggable behaviour". Interfaces do the same job. When do you use which?

| Use a function type when...                       | Use an interface when...                         |
| ------------------------------------------------- | ------------------------------------------------ |
| The behaviour is **one** operation                | The behaviour needs **several** methods (`Name`, `Fee`, `Pay`) |
| Callers will usually pass a small closure          | Implementations hold **state** or configuration (wallet balance, DB connection) |
| e.g. filters, sort comparisons, callbacks          | e.g. storage, payment gateways, notifiers        |

You can also support **both**, with the trick you saw on `Validator` in Lesson 17: give a function type a method so it satisfies the interface.

```go
type Logger interface {
	Log(msg string)
}

type prefixLogger struct{ prefix string }

func (p prefixLogger) Log(msg string) { fmt.Println(p.prefix + msg) }

// LogFunc lets a plain function be used as a Logger.
type LogFunc func(msg string)

func (f LogFunc) Log(msg string) { f(msg) }

func process(l Logger) { l.Log("processing order 7") }

process(prefixLogger{"[app] "})
process(LogFunc(func(msg string) { fmt.Println("custom:", strings.ToUpper(msg)) }))
```

```
[app] processing order 7
custom: PROCESSING ORDER 7
```

This is **exactly** how `http.HandlerFunc` works in Phase 5: `http.Handler` is an interface, and `HandlerFunc` lets you pass a plain function.

## **10. Practical project — Checkout with multiple payment methods**

A shop accepts cash on delivery, cards and a mobile wallet. Each has different rules:

| Method            | Fee   | Rule |
| ----------------- | ----- | ---- |
| Cash on delivery  | none  | max ৳20,000 |
| Card              | 2.5%  | always approved (in this demo) |
| Mobile wallet     | 1.85% | must have enough balance; balance goes down |

`checkout` must work with all three **without knowing which one it has**.

```go
package main

import (
	"errors"
	"fmt"
)

// ===== Money (Lesson 16) =====

type Money int64 // paisa

func Taka(t int64) Money { return Money(t * 100) }

func (m Money) String() string { return fmt.Sprintf("৳%d.%02d", m/100, m%100) }

// percent returns m * basisPoints / 10000 (1.85% = 185 basis points).
func (m Money) percent(basisPoints int64) Money { return m * Money(basisPoints) / 10000 }

// ===== The interface =====

// PaymentMethod is anything that can take a payment.
// Checkout only knows these three methods — nothing about cards or wallets.
type PaymentMethod interface {
	Name() string
	Fee(amount Money) Money
	Pay(amount Money) (txID string, err error)
}

// ===== Implementation 1: cash on delivery =====

type CashOnDelivery struct{}

func (CashOnDelivery) Name() string    { return "Cash on delivery" }
func (CashOnDelivery) Fee(Money) Money { return 0 }
func (CashOnDelivery) Pay(amount Money) (string, error) {
	if amount > Taka(20000) {
		return "", errors.New("cash on delivery is limited to ৳20000.00")
	}
	return "COD-PENDING", nil
}

// ===== Implementation 2: card =====

type Card struct {
	Last4 string
}

func (c Card) Name() string           { return "Card ****" + c.Last4 }
func (c Card) Fee(amount Money) Money { return amount.percent(250) } // 2.5%
func (c Card) Pay(amount Money) (string, error) {
	return "CARD-" + c.Last4 + "-APPROVED", nil
}

// ===== Implementation 3: mobile wallet (has state → pointer receivers) =====

type Wallet struct {
	Phone   string
	Balance Money
	txCount int
}

func (w *Wallet) Name() string           { return "Wallet " + w.Phone }
func (w *Wallet) Fee(amount Money) Money { return amount.percent(185) } // 1.85%
func (w *Wallet) Pay(amount Money) (string, error) {
	if amount > w.Balance {
		return "", fmt.Errorf("insufficient wallet balance: have %v, need %v", w.Balance, amount)
	}
	w.Balance -= amount // must change the real wallet, not a copy
	w.txCount++
	return fmt.Sprintf("WAL-%s-%03d", w.Phone[len(w.Phone)-4:], w.txCount), nil
}

// Compile-time checks: the build fails here if a type stops matching the interface.
var (
	_ PaymentMethod = CashOnDelivery{}
	_ PaymentMethod = Card{}
	_ PaymentMethod = (*Wallet)(nil)
)

// ===== Code that uses the interface =====

type Order struct {
	ID       int
	Subtotal Money
}

func checkout(order Order, pm PaymentMethod) {
	fee := pm.Fee(order.Subtotal)
	total := order.Subtotal + fee

	fmt.Printf("Order #%d via %s\n", order.ID, pm.Name())
	fmt.Printf("  subtotal %v + fee %v = %v\n", order.Subtotal, fee, total)

	txID, err := pm.Pay(total)
	if err != nil {
		fmt.Println("  ✗ payment failed:", err)
		return
	}
	fmt.Println("  ✓ paid, transaction", txID)
}

func main() {
	wallet := &Wallet{Phone: "01711223344", Balance: Taka(5000)}

	payments := []struct {
		order  Order
		method PaymentMethod
	}{
		{Order{1001, Taka(1500)}, CashOnDelivery{}},
		{Order{1002, Taka(75000)}, CashOnDelivery{}},
		{Order{1003, Taka(75000)}, Card{Last4: "4242"}},
		{Order{1004, Taka(2000)}, wallet},
		{Order{1005, Taka(2500)}, wallet},
		{Order{1006, Taka(1000)}, wallet},
	}

	for _, p := range payments {
		checkout(p.order, p.method)
	}

	fmt.Println("wallet balance left:", wallet.Balance)
}
```

### **Run the project**

```
go run .
```

Output:

```
Order #1001 via Cash on delivery
  subtotal ৳1500.00 + fee ৳0.00 = ৳1500.00
  ✓ paid, transaction COD-PENDING
Order #1002 via Cash on delivery
  subtotal ৳75000.00 + fee ৳0.00 = ৳75000.00
  ✗ payment failed: cash on delivery is limited to ৳20000.00
Order #1003 via Card ****4242
  subtotal ৳75000.00 + fee ৳1875.00 = ৳76875.00
  ✓ paid, transaction CARD-4242-APPROVED
Order #1004 via Wallet 01711223344
  subtotal ৳2000.00 + fee ৳37.00 = ৳2037.00
  ✓ paid, transaction WAL-3344-001
Order #1005 via Wallet 01711223344
  subtotal ৳2500.00 + fee ৳46.25 = ৳2546.25
  ✓ paid, transaction WAL-3344-002
Order #1006 via Wallet 01711223344
  subtotal ৳1000.00 + fee ৳18.50 = ৳1018.50
  ✗ payment failed: insufficient wallet balance: have ৳416.75, need ৳1018.50
wallet balance left: ৳416.75
```

### **What did we practice?**

- `checkout` depends only on the `PaymentMethod` interface. Adding a new method (say, bank transfer) means writing **one new type**; `checkout` never changes
- `CashOnDelivery{}` has no fields and still implements the interface
- `Wallet` uses **pointer receivers** because `Pay` changes the balance. The same `wallet` pointer is used three times, and the balance goes down each time
- `Card` and `CashOnDelivery` use **value receivers**: they don't change
- `var _ PaymentMethod = (*Wallet)(nil)` checks all three types at compile time
- `[]struct{ order Order; method PaymentMethod }` is an **anonymous struct** slice: handy for a short list of test cases (you'll see this a lot in Phase 7's table-driven tests)
- Fees use **basis points** (1/100 of a percent) with integer `Money`, so `1.85%` needs no floats

Try this: change `Wallet`'s three methods to value receivers `(w Wallet)` and run again. It still compiles (a pointer `*Wallet` has the value-receiver methods too, so even the compile-time check passes), but:

```
Order #1006 via Wallet 01711223344
  subtotal ৳1000.00 + fee ৳18.50 = ৳1018.50
  ✓ paid, transaction WAL-3344-001
wallet balance left: ৳5000.00
```

Every wallet payment succeeds, the balance never goes down, and every transaction ID is `001`, because each `Pay` changed a copy. That's the Section 6 bug in real code, and only careful receiver choice (or a test, Phase 7) catches it.

## **11. Common mistakes**

| Mistake                                                     | Fix |
| ----------------------------------------------------------- | --- |
| Value receivers on methods that change state                | Pointer receivers, and pass `&value` |
| "does not implement ... (method X has pointer receiver)"    | Pass a pointer: `&value` |
| Method signature almost matches (`int` vs `float64`, extra parameter) | Match the interface exactly; read the `have`/`want` lines |
| Calling a method on a nil interface variable                | Make sure it was assigned |
| Expecting an interface to see later changes to a struct you stored in it | It holds a copy; store a pointer |
| Huge interfaces with 10+ methods "just in case"             | Small interfaces; ask only for what the function uses |
| Creating an interface when there is only one implementation and no need to swap | Start with the concrete type; add the interface when a second one (or a test fake) appears |
| Putting fields in an interface                              | Interfaces only list methods; add a getter method if needed |

## **12. Practice exercises**

### **Exercise 1 — Shapes**

Add `Triangle` (sides `A`, `B`, `C`; area with Heron's formula) to the `Shape` example. Add a compile-time check for it. Write `largest(shapes []Shape) Shape` that returns the shape with the biggest area.

### **Exercise 2 — Read the errors**

Make each of these mistakes on purpose, read the compiler error, then fix it:

1. Remove `Perimeter` from `Circle`
2. Change `Rectangle.Area` to return `int`
3. Give `Rectangle.Area` a pointer receiver and pass `Rectangle{}` to `describe`

### **Exercise 3 — Discount strategies**

Write `type Discount interface { Apply(total Money) Money; Label() string }` with three implementations: `PercentOff`, `FlatOff` (with a minimum spend), and `BuyXGetY` (needs item count, so think about what data it needs). Apply a `[]Discount` to a total and print each step. Then compare with Lesson 17's closure version: which was easier to write? Which is easier to print or inspect?

### **Exercise 4 — Stateful notifier**

Write `RateLimitedSender` that wraps another `Notifier` and allows only `N` messages, then returns an error:

```go
type RateLimitedSender struct {
	Next  Notifier
	Limit int
	sent  int
}
```

Should its `Send` use a value or a pointer receiver? Try both and explain the result. (Wrapping one implementation inside another is the **decorator** pattern: the middleware idea from Lesson 17, done with interfaces.)

### **Exercise 5 — Stringer**

Add `String() string` to `Card` so that `fmt.Println(card)` prints `Card ****4242` instead of `{4242}`. Then add a `var _ fmt.Stringer = Card{}` check. Which standard-library interface did you just implement?

### **Exercise 6 — Bank transfer**

Add a fourth payment method, `BankTransfer`, to the project: flat fee ৳25, minimum payment ৳1,000, transaction IDs `BANK-0001`, `BANK-0002`, ... Do **not** change `checkout`. Which receiver type do you need, and why?

### **Bonus — Fake payment for testing**

Write `FakePayment` with fields `FailWith string` and `Calls []Money`. Its `Pay` records every amount in `Calls`, and returns an error if `FailWith` is set. Use it to check, in `main`, that `checkout` charged exactly `subtotal + fee`. This is the core idea of testing with fakes in Phase 7.

## **Phase 3 progress**

**Interfaces, Error Handling & Generics**

# **1/7**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches
- 22\. Standard Interfaces: `io.Reader` / `io.Writer`
- 23\. Errors as Values
- 24\. Defer, Panic & Recover
- 25\. Generics
- 26\. Interface Design + Phase 3 capstone

Next lesson — **Lesson 21: `any`, Type Assertions & Type Switches**: getting the concrete type back out of an interface, checking which extra methods a value has, embedding interfaces, `fmt.Stringer`, and the famous "nil interface that isn't nil" trap.
