# **Phase 2 — Go Core Concepts**

## **Lesson 16: Custom Types, Type Conversion & Enums**

Phase 2

Lesson 16 of 19

Intermediate Beginner

So far you have used Go's built-in types: `int`, `float64`, `string`, `bool`. Real backend code needs more meaning than that. An `int` can be a user ID, a product ID, a price in paisa or an order status, and Go can stop you from mixing them up.

In this lesson you will make your own types, convert safely between types, and build **enums**. Go has no `enum` keyword, so you build them with `iota`.

If you come from TypeScript/NestJS, this lesson replaces three things you know:

| TypeScript                                      | Go                                   |
| ----------------------------------------------- | ------------------------------------ |
| `type UserId = number & { __brand: "UserId" }` (branded type) | `type UserID int`        |
| `type Amount = number` (alias)                  | `type Amount = float64`              |
| `enum OrderStatus { Pending, Paid }`            | `type OrderStatus int` + `iota`      |

### **What you'll learn**

- Defined types and their underlying type
- Type definition vs type alias
- Methods on non-struct types
- Type conversion rules, and how conversions lose data
- Enums with `iota`
- The `String()` method, validation and parsing for enums
- Bit flags for permissions
- String-based enums for JSON and databases
- Making an enum read and write JSON as text

## **1. Why custom types?**

Look at this function:

```go
func transferMoney(fromUser int, toUser int, amount int) { ... }
```

Nothing stops you from calling it in the wrong order:

```go
transferMoney(amount, fromUser, toUser) // compiles, and is a bug
```

All three are `int`, so the compiler cannot help. This mistake has a name: **primitive obsession**. Custom types fix it by giving each value its own type.

## **2. Defined types**

```go
type UserID int
type ProductID int
```

`type UserID int` creates a **new type** called `UserID`. Its **underlying type** is `int`: it stores data like an `int`, and supports `+`, `<`, `==` like an `int`. But Go treats it as a different type.

```go
func findUser(id UserID) string {
	return fmt.Sprintf("user #%d", id)
}

func main() {
	fmt.Println(findUser(UserID(7)))

	pid := ProductID(7)
	findUser(pid) // compile error
}
```

The compiler stops you:

```
cannot use pid (variable of int type ProductID) as UserID value in argument to findUser
```

To pass it anyway you must convert it on purpose: `findUser(UserID(pid))`. The conversion makes the decision visible in the code.

Even a plain `int` variable needs a conversion:

```go
var n int = 5
var id UserID = n         // error: cannot use n (variable of type int) as UserID value
var id2 UserID = UserID(n) // OK
```

`%T` prints the type, including the package:

```go
var u UserID = 5
fmt.Printf("%v %T\n", u, u) // 5 main.UserID
```

## **3. Type definition vs type alias**

There is one character of difference: `=`.

```go
type UserID int       // definition: a NEW type
type Amount = float64 // alias: ANOTHER NAME for float64
```

```go
var a Amount = 99.5
var f float64 = a // OK, Amount and float64 are the same type
fmt.Printf("%v %T\n", f, a) // 99.5 float64
```

Note that `%T` prints `float64`, not `Amount`: the alias does not exist as a separate type.

| Feature                          | Definition `type X int` | Alias `type X = int` |
| -------------------------------- | ----------------------- | -------------------- |
| New, separate type               | Yes                     | No                   |
| Needs conversion to/from `int`   | Yes                     | No                   |
| Can add methods                  | Yes                     | No (for built-in types) |
| Typical use                      | Domain types, enums     | Moving code between packages, shortening long names |

Built-in examples of aliases: `byte` = `uint8`, `rune` = `int32`, `any` = `interface{}`.

**Rule of thumb:** use a definition. Aliases are mainly a refactoring tool.

## **4. Methods on non-struct types**

In Lesson 10 you added methods to structs. You can add methods to **any defined type** in your package, including types built on `int`, `float64` or `string`.

### **Money in paisa**

Never store money in `float64`: `0.1 + 0.2` is not exactly `0.3`. Store the smallest unit (paisa, cents) in an integer:

```go
// Money stores an amount in paisa (1 taka = 100 paisa).
type Money int64

func (m Money) String() string {
	return fmt.Sprintf("৳%d.%02d", m/100, m%100)
}

func (m Money) Add(other Money) Money {
	return m + other
}

func (m Money) MulPercent(p int64) Money {
	return m * Money(p) / 100
}
```

```go
price := Money(150050)
fmt.Println(price)                      // ৳1500.50
fmt.Println(price.Add(2550))            // ৳1526.00
fmt.Println("VAT:", price.MulPercent(15)) // VAT: ৳225.07
```

Why does `fmt.Println(price)` print `৳1500.50` and not `150050`? Because `Money` has a `String() string` method. `fmt` checks for that method and calls it. (You'll learn *how* this works in Phase 3: it is the `fmt.Stringer` interface.)

> This simple `String()` prints negative amounts wrongly (for example `-150` gives `৳-1.-50`). Exercise 2 asks you to fix it.

### **Temperature conversion**

```go
type Celsius float64
type Fahrenheit float64

func (c Celsius) ToFahrenheit() Fahrenheit {
	return Fahrenheit(c*9/5 + 32)
}

fmt.Println(Celsius(100).ToFahrenheit()) // 212
```

Now you cannot accidentally add a `Celsius` to a `Fahrenheit`.

**Limit:** you can only add methods to types defined **in your own package**. You cannot write `func (i int) Double()`; define `type MyInt int` first.

## **5. Type conversion**

Go **never converts automatically** between types. You write `T(value)`:

```go
total := 7
count := 2
fmt.Println(total / count)                   // 3   (integer division)
fmt.Println(float64(total) / float64(count)) // 3.5
```

Mixing types is a compile error, even when it looks harmless:

```go
var price Money = 100
var rate float64 = 1.5
fmt.Println(price * rate) // invalid operation: price * rate (mismatched types Money and float64)
```

### **Conversions that lose data**

The compiler allows these, but you must know what happens:

```go
x := 9.99
fmt.Println(int(x)) // 9: the decimal part is cut off, NOT rounded

big := 300
fmt.Println(int8(big), uint8(big)) // 44 44: the value wraps around
```

`int8` holds -128 to 127, so 300 does not fit. Go keeps only the lowest 8 bits (300 - 256 = 44) and gives **no error**. Check the range yourself before converting down to a smaller type.

To round a float instead of cutting it, use `math.Round(x)` first (Lesson 13).

### **The `string(int)` trap**

```go
n := 65
fmt.Println(string(n)) // "A", not "65"!
```

`string(n)` treats the number as a Unicode code point, so 65 becomes `"A"`. `go vet` warns you:

```
conversion from int to string yields a string of one rune, not a string of digits
```

| You want             | Write                    |
| -------------------- | ------------------------ |
| `65` → `"65"`        | `strconv.Itoa(65)`       |
| `"42"` → `42`        | `strconv.Atoi("42")` (check `err`) |
| code point → character | `string(rune(65))` → `"A"` |

```go
n, err := strconv.Atoi("42a")
fmt.Println(n, err) // 0 strconv.Atoi: parsing "42a": invalid syntax
```

### **Untyped constants convert themselves**

A constant without a type (Lesson 2) adapts to the type it meets:

```go
const discount = 10
var price Money = 5000
fmt.Println(price - discount) // ৳49.90 — discount became Money(10)
```

That is why you can write `price.Add(2550)` without `Money(2550)`: `2550` is an untyped constant.

### **Conversion rules summary**

| From → To                                  | Allowed? |
| ------------------------------------------ | -------- |
| `int` ↔ `float64` ↔ other numbers          | Yes, `T(x)` (may lose data) |
| `UserID` ↔ `int` ↔ `ProductID` (same underlying type) | Yes, `T(x)` |
| `string` ↔ `[]byte` / `[]rune`             | Yes (Lesson 11) |
| number ↔ string of digits                  | No: use `strconv` |
| `int` ↔ `bool`                             | No: write `n != 0` |

## **6. Enums with `iota`**

Go has no `enum` keyword. The idiom is: a defined type + a `const` block + `iota`.

`iota` is a counter that only exists inside a `const` block. It starts at `0` and goes up by one on each line:

```go
type Weekday int

const (
	Sunday Weekday = iota // 0
	Monday                // 1  (type and "= iota" repeat automatically)
	Tuesday               // 2
	Wednesday             // 3
	Thursday              // 4
	Friday                // 5
	Saturday              // 6
)

fmt.Println(Sunday, Wednesday, Saturday) // 0 3 6
```

A line with no `= ...` repeats the expression of the line above, with the new `iota` value.

### **Start with an "unknown" zero value**

Every Go variable starts at its zero value (Lesson 2). For an enum, that is the first constant. If the first constant is a real state, a variable you **forgot to set** looks valid:

```go
type OrderStatus int

const (
	StatusUnknown OrderStatus = iota // 0 — means "not set"
	StatusPending                    // 1
	StatusPaid                       // 2
	StatusShipped                    // 3
	StatusDelivered                  // 4
	StatusCancelled                  // 5
)
```

Now `var s OrderStatus` is `StatusUnknown`, which you can detect. Two common styles:

- `Unknown = iota` as the first constant (above), or
- `_ = iota` to skip `0`, so the first real value is `1`.

### **`iota` in expressions**

`iota` can be part of an expression. File sizes:

```go
type ByteSize int64

const (
	_           = iota             // skip 0
	KB ByteSize = 1 << (10 * iota) // 1 << 10 = 1024
	MB                             // 1 << 20
	GB                             // 1 << 30
)

fmt.Println(KB, MB, GB) // 1024 1048576 1073741824
```

`1 << n` means "1 shifted left n bits", which is 2ⁿ.

## **7. Making an enum useful: `String`, `IsValid`, `Parse`**

A raw enum prints as a number: `fmt.Println(StatusPaid)` prints `2`. Three small functions make it pleasant to use.

### **A. `String()` — readable output**

```go
var statusNames = map[OrderStatus]string{
	StatusUnknown:   "unknown",
	StatusPending:   "pending",
	StatusPaid:      "paid",
	StatusShipped:   "shipped",
	StatusDelivered: "delivered",
	StatusCancelled: "cancelled",
}

func (s OrderStatus) String() string {
	if name, ok := statusNames[s]; ok {
		return name
	}
	return "OrderStatus(" + strconv.Itoa(int(s)) + ")"
}
```

```go
fmt.Println(StatusPaid, StatusUnknown, OrderStatus(42)) // paid unknown OrderStatus(42)
fmt.Printf("%v %d %s\n", StatusShipped, StatusShipped, StatusShipped) // shipped 3 shipped
```

`%d` still gives you the number. Note the fallback for unknown values: `OrderStatus(42)` is legal Go, so `String()` must not crash or print an empty string.

### **B. `IsValid()` — reject bad values**

Anyone can write `OrderStatus(42)`. Go cannot stop it, so validate at the edges (API input, database rows):

```go
func (s OrderStatus) IsValid() bool {
	return s > StatusUnknown && s <= StatusCancelled
}

var s OrderStatus
fmt.Println(s, s.IsValid()) // unknown false
```

### **C. `Parse...()` — text to enum**

Input from users, JSON or a database arrives as text:

```go
func ParseOrderStatus(text string) (OrderStatus, error) {
	text = strings.ToLower(strings.TrimSpace(text))
	for status, name := range statusNames {
		if name == text && status != StatusUnknown {
			return status, nil
		}
	}
	return StatusUnknown, errors.New("invalid order status: " + text)
}
```

```go
st, err := ParseOrderStatus(" Shipped ")
fmt.Println(st, err) // shipped <nil>

_, err = ParseOrderStatus("lost")
fmt.Println(err) // invalid order status: lost
```

This is the same `(value, error)` pattern as `strconv.Atoi`.

> **Tool tip:** for big enums, the official `stringer` tool generates `String()` for you (`go generate`). You'll use it in Phase 7. Write it by hand for now so you understand it.

## **8. Bit flags — several options in one value**

Sometimes a value can be **several things at once**, like file permissions (read + write). Give each flag its own bit with `1 << iota`:

```go
type Permission uint8

const (
	PermRead   Permission = 1 << iota // 001 = 1
	PermWrite                         // 010 = 2
	PermDelete                        // 100 = 4
)

func (p Permission) Has(flag Permission) bool {
	return p&flag != 0
}
```

| Operation        | Operator | Example                |
| ---------------- | -------- | ---------------------- |
| Combine flags    | `\|`     | `PermRead \| PermWrite` |
| Add a flag       | `\|=`    | `perm \|= PermDelete`   |
| Remove a flag    | `&^=`    | `perm &^= PermWrite`    |
| Check a flag     | `&`      | `perm&PermWrite != 0`   |

```go
perm := PermRead | PermWrite
fmt.Println(perm, perm.Has(PermWrite), perm.Has(PermDelete)) // 3 true false

perm |= PermDelete // add delete
perm &^= PermWrite // remove write
fmt.Printf("%03b\n", perm) // 101 → read + delete
```

`&^` ("AND NOT", bit clear) is Go-specific: it turns off the bits that are set in the right side.

## **9. String-based enums**

The base type does not have to be `int`:

```go
type Role string

const (
	RoleAdmin    Role = "admin"
	RoleManager  Role = "manager"
	RoleCustomer Role = "customer"
)

func (r Role) IsValid() bool {
	switch r {
	case RoleAdmin, RoleManager, RoleCustomer:
		return true
	}
	return false
}
```

```go
type User struct {
	Name string `json:"name"`
	Role Role   `json:"role"`
}

data, _ := json.Marshal(User{Name: "Rahim", Role: RoleAdmin})
fmt.Println(string(data))               // {"name":"Rahim","role":"admin"}
fmt.Println(Role("superuser").IsValid()) // false
```

### **`int` + `iota` or `string`?**

| Use `int` + `iota` when...                    | Use `string` when...                          |
| --------------------------------------------- | --------------------------------------------- |
| The values have an order (`Pending < Paid`)   | The value goes into JSON, logs or a DB column and must be readable |
| You need bit flags                            | Other services or a frontend read the value    |
| It only lives inside your program             | You want `SELECT * FROM users WHERE role = 'admin'` to make sense |

Backend APIs often use **string enums**. Use `iota` enums inside your program, and for flags.

## **10. `iota` enums in JSON**

An `int` enum goes into JSON as a number:

```go
type Order struct {
	ID     int         `json:"id"`
	Status OrderStatus `json:"status"`
}

data, _ := json.Marshal(Order{ID: 1, Status: StatusPaid})
fmt.Println(string(data)) // {"id":1,"status":2}
```

A frontend developer reading `"status":2` has to guess what `2` means. You can keep `iota` in Go and still write text in JSON by adding two methods: `MarshalText` and `UnmarshalText`. `encoding/json` checks for these methods (like `fmt` checks for `String()`):

```go
// MarshalText lets encoding/json write the status as "paid" instead of 2.
func (s OrderStatus) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// UnmarshalText lets encoding/json read "paid" back into StatusPaid.
func (s *OrderStatus) UnmarshalText(text []byte) error {
	parsed, err := ParseOrderStatus(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}
```

Note the **pointer receiver** on `UnmarshalText` (Lesson 10): it must change the value. Now:

```
{"id":1,"status":"paid"}
```

and invalid input such as `"status":"lost"` makes `json.Unmarshal` return an error. You get readable JSON **and** validation.

## **11. Practical project — Order status workflow**

An order moves through statuses, but not every move is allowed: a delivered order cannot go back to pending, and a shipped order cannot be cancelled. This is a **state machine**, and enums are how you build one.

This project combines everything in the lesson: `Money`, `OrderID`, the `OrderStatus` enum with `String`/`MarshalText`/`UnmarshalText`, and a map of allowed transitions.

```go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// ===== Money =====

// Money stores an amount in paisa (1 taka = 100 paisa) so we never get float rounding errors.
type Money int64

func Taka(t int64) Money { return Money(t * 100) }

func (m Money) String() string {
	return fmt.Sprintf("৳%d.%02d", m/100, m%100)
}

// ===== OrderStatus enum =====

type OrderStatus int

const (
	StatusUnknown OrderStatus = iota
	StatusPending
	StatusPaid
	StatusShipped
	StatusDelivered
	StatusCancelled
)

var statusNames = [...]string{"unknown", "pending", "paid", "shipped", "delivered", "cancelled"}

func (s OrderStatus) String() string {
	if s < 0 || int(s) >= len(statusNames) {
		return "OrderStatus(" + strconv.Itoa(int(s)) + ")"
	}
	return statusNames[s]
}

// MarshalText lets encoding/json write the status as "paid" instead of 2.
func (s OrderStatus) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// UnmarshalText lets encoding/json read "paid" back into StatusPaid.
func (s *OrderStatus) UnmarshalText(text []byte) error {
	for i, name := range statusNames {
		if name == string(text) && i != int(StatusUnknown) {
			*s = OrderStatus(i)
			return nil
		}
	}
	return fmt.Errorf("invalid order status %q", text)
}

// allowedNext lists the legal transitions: the state machine.
var allowedNext = map[OrderStatus][]OrderStatus{
	StatusPending: {StatusPaid, StatusCancelled},
	StatusPaid:    {StatusShipped, StatusCancelled},
	StatusShipped: {StatusDelivered},
}

func (s OrderStatus) CanMoveTo(next OrderStatus) bool {
	for _, allowed := range allowedNext[s] {
		if allowed == next {
			return true
		}
	}
	return false
}

// ===== Order =====

type OrderID int

type Order struct {
	ID     OrderID     `json:"id"`
	Total  Money       `json:"total"`
	Status OrderStatus `json:"status"`
}

func NewOrder(id OrderID, total Money) Order {
	return Order{ID: id, Total: total, Status: StatusPending}
}

func (o *Order) MoveTo(next OrderStatus) error {
	if !o.Status.CanMoveTo(next) {
		return errors.New("cannot move order from " + o.Status.String() + " to " + next.String())
	}
	o.Status = next
	return nil
}

func main() {
	order := NewOrder(1001, Taka(2500)+150)
	fmt.Printf("Order %d: %v (%v)\n", order.ID, order.Total, order.Status)

	steps := []OrderStatus{StatusPaid, StatusShipped, StatusCancelled, StatusDelivered}
	for _, next := range steps {
		if err := order.MoveTo(next); err != nil {
			fmt.Println("  ✗", err)
			continue
		}
		fmt.Println("  ✓ now", order.Status)
	}

	data, _ := json.Marshal(order)
	fmt.Println(string(data))

	var incoming Order
	err := json.Unmarshal([]byte(`{"id":1002,"total":99900,"status":"paid"}`), &incoming)
	fmt.Println(incoming.ID, incoming.Total, incoming.Status, err)

	err = json.Unmarshal([]byte(`{"id":1003,"total":100,"status":"lost"}`), &incoming)
	fmt.Println("error:", err)
}
```

### **Run the project**

```
go run .
```

Output:

```
Order 1001: ৳2501.50 (pending)
  ✓ now paid
  ✓ now shipped
  ✗ cannot move order from shipped to cancelled
  ✓ now delivered
{"id":1001,"total":250150,"status":"delivered"}
1002 ৳999.00 paid <nil>
error: invalid order status "lost"
```

### **What did we practice?**

- `OrderID` and `Money` stop IDs and amounts from being mixed up
- `Money` in paisa avoids float rounding errors
- `statusNames` is an **array** indexed by the enum, a fast alternative to a map
- `allowedNext` is a map from status to a slice: a state machine in a few lines
- A missing map key returns the zero value (Lesson 8), so `Delivered` and `Cancelled` have no next status automatically
- `MarshalText`/`UnmarshalText` give readable JSON and reject invalid statuses

Notice that `Total` is still a number in JSON (`250150`). That is on purpose: APIs usually send money in the smallest unit as an integer, so no client ever rounds it wrongly.

## **12. Common mistakes**

| Mistake                                                   | Fix |
| --------------------------------------------------------- | --- |
| `string(65)` to get `"65"`                                | `strconv.Itoa(65)` |
| `int(9.99)` expecting `10`                                | `int(math.Round(9.99))` |
| Converting a big number to `int8`/`uint8` with no check   | Check the range first; Go wraps silently |
| First enum constant is a real state, so unset values look valid | Make `0` mean `Unknown`, or skip it with `_ = iota` |
| Adding a constant in the middle of an `iota` block that is stored in a DB or file | Every value after it shifts. Only append at the end, or use string enums for stored data |
| Using `type X = int` (alias) when you wanted a new type   | Remove the `=` |
| Storing money in `float64`                                | Integer of the smallest unit (`type Money int64`) |
| Forgetting `String()` fallback for unknown values        | Return something like `OrderStatus(42)` |

## **13. Practice exercises**

### **Exercise 1 — Strong IDs**

Create `type CustomerID int` and `type InvoiceID int`. Write `func GetInvoice(customer CustomerID, invoice InvoiceID)`. Call it with the arguments in the wrong order and read the compiler error. Then fix the call.

### **Exercise 2 — Fix negative money**

`Money(-150).String()` currently prints `৳-1.-50`. Change `String()` so it prints `-৳1.50`. Hint: if `m < 0`, remember the sign and work with `-m`.

### **Exercise 3 — Payment method enum**

Create a `PaymentMethod` enum with `iota`: `PaymentUnknown`, `Cash`, `Card`, `BKash`, `BankTransfer`. Add:

- `String()` using an array, with a fallback
- `IsValid()`
- `ParsePaymentMethod(text string) (PaymentMethod, error)`, case-insensitive

Test it with `"card"`, `" BKASH "` and `"crypto"`.

### **Exercise 4 — Log levels**

Create `type LogLevel int` with `Debug`, `Info`, `Warn`, `Error`. Write `func logMessage(min LogLevel, level LogLevel, msg string)` that only prints when `level >= min`, in the format `[WARN] disk almost full`. This is why `iota` order matters.

### **Exercise 5 — Permission flags**

Extend `Permission` with `PermCreate` and `PermExport`. Write:

- `func (p Permission) String() string` that prints flags like `read|write|delete`
- presets `RoleViewer = PermRead` and `RoleEditor = PermRead | PermWrite | PermCreate`

Print each preset, then remove `PermWrite` from an editor and print it again.

### **Exercise 6 — Stored enum (thinking exercise)**

Your `OrderStatus` is saved in a database as an integer. A new requirement adds `StatusRefunded`, and someone puts it between `StatusPaid` and `StatusShipped`. What happens to existing orders saved as `3` (shipped)? Write two ways to avoid this problem as comments in your code.

### **Bonus — Ticket workflow**

Build a support-ticket state machine like the project: `Open → InProgress → Resolved → Closed`, with `Resolved → Open` allowed (customer reopens). Use a string enum this time, and make invalid JSON input fail.

## **Phase 2 progress**

**Go Core Concepts**

# **6/9**

- 11\. Strings and Runes ✅
- 12\. Packages and Modules ✅
- 13\. Go Standard Library ✅
- 14\. Working with JSON ✅
- 15\. File Handling ✅
- 16\. Custom Types, Type Conversion & Enums ✅
- 17\. Closures & Function Types
- 18\. Slices & Maps Deep Dive
- 19\. Building CLI Tools (Phase 2 capstone)

Next lesson — **Lesson 17: Closures & Function Types**: functions that remember state, functions as strategies, Go 1.22 loop variables, `for i := range 10`, and labeled `break`/`continue`.
