# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 26: Interface Design + Phase 3 Capstone**

Phase 3

Lesson 26 of 26 (Phase 3: 7 of 7)

Intermediate → Advanced

Lessons 20–25 taught **how** interfaces, errors and generics work. This lesson is about **design**: where to put an interface, how big to make it, and when not to create one at all. These few rules are what make Go code easy to change and test, and they're the most common topic in Go code reviews.

Then the **Phase 3 capstone**: rebuild your Lesson 19 `inv` CLI as a real multi-package program. Business rules sit behind a `Store` interface, there are two storage implementations, structured errors become exit codes, and the CLI reads and writes through `io.Reader`/`io.Writer`.

If you come from NestJS, some of this will feel **opposite** to what you know:

| NestJS habit                                              | Go habit |
| --------------------------------------------------------- | -------- |
| Write `IProductService` next to `ProductService`, always  | No interface until something **needs** it |
| Interface lives with the **implementation** (provider)    | Interface lives with the **consumer** (user) |
| Big interfaces: one per service, all methods              | Small interfaces: only the methods the consumer calls |
| DI container wires providers by token                     | Pass dependencies to a constructor: `NewService(store, clock)` |
| `implements` makes the link explicit                      | Implicit; add `var _ Store = (*MemStore)(nil)` to check |

### **What you'll learn**

- "Accept interfaces, return structs"
- Define interfaces where they're **used**
- Keep interfaces small; split by what each consumer needs
- When an interface is worth adding, and when it's clutter
- Passing dependencies in through constructors
- Struct embedding to reuse an implementation
- Designing errors as part of your API
- Organizing a program into `cmd/` and `internal/` packages
- **Capstone:** `inv` v2

## **1. Accept interfaces, return structs**

The most quoted Go design rule.

**Accept interfaces:** a function **parameter** should be the smallest interface that does the job. The caller can then pass anything that fits: a file, a buffer, a fake.

```go
func writeReport(w io.Writer, ...) error // ✓ works with stdout, files, buffers, HTTP responses
func writeReport(f *os.File, ...) error  // ✗ only files: hard to test, hard to reuse
```

**Return structs:** a constructor should return the **concrete type**, not an interface.

```go
func New() *Store       // ✓ caller gets every method, and can still pass it as a Store
func New() inventory.Store // ✗ hides the extra methods (Snapshot, Flush...), and locks the caller in
```

Why return concrete types?

- The caller gets **all** methods, not just the ones in some interface
- The caller decides which interface (if any) to store it as. Implicit interfaces make this free
- Adding a method to a struct doesn't break anyone. Adding a method to an interface breaks **every** implementation

Exceptions: functions that must hide **which** type they return (like `errors.New` returning `error`, or a factory picking an implementation by config) return an interface. `error` is the most common exception.

## **2. Define interfaces where they're used**

In Java or NestJS, the interface sits next to the class that implements it. In Go, it usually sits next to the code that **calls** it, and lists only what **that** code needs.

```go
package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

type Product struct {
	Name  string
	Stock int
}

// ----- A big store with many methods (imagine a database store) -----

type DBStore struct{ rows []Product }

func (s *DBStore) List() ([]Product, error) { return s.rows, nil }
func (s *DBStore) Save(p Product) error     { s.rows = append(s.rows, p); return nil }
func (s *DBStore) Delete(name string) error { return nil }
func (s *DBStore) Migrate() error           { return nil }
func (s *DBStore) Backup(w io.Writer) error { return nil }

// ----- The consumer defines only what IT needs -----

// productLister is all that the low-stock report needs.
type productLister interface {
	List() ([]Product, error)
}

func lowStockReport(src productLister, limit int, w io.Writer) error {
	products, err := src.List()
	if err != nil {
		return err
	}
	for _, p := range products {
		if p.Stock <= limit {
			fmt.Fprintf(w, "LOW: %s (%d left)\n", p.Name, p.Stock)
		}
	}
	return nil
}

// ----- A fake for checking the report: 3 lines, no database -----

type fakeLister []Product

func (f fakeLister) List() ([]Product, error) { return f, nil }

func main() {
	db := &DBStore{rows: []Product{{"Laptop", 2}, {"Mouse", 40}, {"Desk", 0}}}
	lowStockReport(db, 2, os.Stdout)

	var buf strings.Builder
	lowStockReport(fakeLister{{"Pen", 1}, {"Paper", 99}}, 5, &buf)
	fmt.Printf("fake report: %q\n", buf.String())
}
```

```
LOW: Laptop (2 left)
LOW: Desk (0 left)
fake report: "LOW: Pen (1 left)\n"
```

What happened:

- `DBStore` has five methods. `lowStockReport` only needs `List`, so it declares its **own** one-method interface, `productLister`, right next to itself. It's lowercase: it's a private detail of this code
- `DBStore` never mentions `productLister`, but satisfies it automatically (implicit implementation, Lesson 20)
- Checking the report needs **three lines** of fake, not a fake of all five methods
- `lowStockReport` writes to an `io.Writer` (Lesson 22), so its output can be captured in a `strings.Builder`

**Rule:** the **consumer** owns the interface. The provider just has methods.

## **3. Keep interfaces small**

> "The bigger the interface, the weaker the abstraction." (Rob Pike)

`io.Reader` has one method, and thousands of types implement it. An interface with 15 methods will have exactly one implementation forever, because nobody wants to write the other 14.

Split a big interface by **who uses what**:

```go
type ProductReader interface {
	List() ([]Product, error)
	Get(id ProductID) (Product, error)
}

type ProductWriter interface {
	Save(p Product) error
	Delete(id ProductID) error
}

type ProductStore interface { // for the code that needs both (Lesson 21's embedding)
	ProductReader
	ProductWriter
}
```

A report function asks for a `ProductReader`. The compiler then guarantees it can't change data, and its test fakes stay tiny.

The capstone's `Store` has five methods, because the `Service` really uses all five. That's fine: "small" means **no unused methods**, not "always one".

## **4. When is an interface worth it?**

Add an interface when **at least one** of these is true:

| Reason                               | Example |
| ------------------------------------ | ------- |
| There are (or soon will be) **two or more implementations** | memory store + JSON-file store + (Phase 6) PostgreSQL store |
| You need a **fake in tests** for something slow, random or external | database, HTTP API, email sender, clock, random IDs |
| You want to **cut a dependency** between packages | `inventory` must not import `jsonfile` |

Don't add one when:

- There's **one implementation** and no test needs a fake. `type ProductService interface` + `type productService struct`, used only together, is pure noise in Go
- It just mirrors every method of one struct "to be safe". This is called **interface pollution**
- A **function type** is enough (Lesson 20 Section 9). For a single behaviour like "what time is it?", `now func() time.Time` is simpler than a `Clock` interface. The capstone uses exactly that

It's easy to add an interface **later**: because implementation is implicit, the existing struct already satisfies it, and you only change the consumer's parameter type. Start concrete, and extract when a real need appears.

## **5. Pass dependencies in**

Code that creates its own dependencies can't be tested or reconfigured:

```go
// ✗ hidden dependencies: always the real file, always the real clock
func (s *Service) Add(...) {
	store, _ := jsonfile.Open("inventory.json")
	p.UpdatedAt = time.Now()
}
```

Instead, the constructor **receives** them, and they're stored as fields:

```go
// ✓ dependencies are visible and replaceable
type Service struct {
	store Store            // interface: memory, file, database...
	now   func() time.Time // function: real clock or a fixed one
}

func NewService(store Store, now func() time.Time) *Service {
	return &Service{store: store, now: now}
}
```

`main` builds the real ones and passes them in. A test builds fakes. This is **dependency injection**, without a framework: the "DI container" is a few lines in `main`. Go projects rarely use DI libraries; explicit wiring is easy to read and the compiler checks it.

## **6. Reuse an implementation with struct embedding**

The capstone's file store needs every in-memory operation **plus** loading and saving. Instead of copying the memory store's code, it **embeds** it (Lesson 10's struct embedding, now with interfaces):

```go
type Store struct {
	*memory.Store // promoted: List, Get, Save, Delete, NextID
	path          string
}
```

All of `*memory.Store`'s methods become methods of `jsonfile.Store`, so it satisfies `inventory.Store` with **no** extra code. It then adds `Flush()` to write the file. That makes `-dry-run` trivial: run the command, then skip `Flush()`.

Embedding is **not inheritance**: `memory.Store`'s methods don't know they're inside a `jsonfile.Store`. For "reuse this implementation and add a bit", it's exactly right.

## **7. Errors are part of your API**

Callers depend on your errors as much as your return values (Lesson 23). Design them on purpose:

- **Document** which sentinel/type each method can return: `// Get returns an error wrapping ErrNotFound`
- **All implementations must agree.** Both the memory store and any future database store must wrap `inventory.ErrNotFound`, or code doing `errors.Is(err, ErrNotFound)` breaks when you switch stores
- **Define errors in the consumer's package** (`inventory`), not in each store, so the service and CLI can check them without importing every implementation
- **Map errors at the edge**: the CLI turns them into exit codes, and a web server (Phase 5) will turn them into status codes. The business code never knows about either

## **8. Package layout: `cmd/` and `internal/`**

From Lesson 12: the standard layout for a Go program:

```
inventory/
├── go.mod                       module example.com/inventory
├── cmd/
│   ├── inv/main.go              the CLI (package main): flags, output, exit codes
│   └── demo/main.go             a second program using the same packages
└── internal/
    ├── inventory/               business rules + the Store interface + errors
    │   ├── product.go
    │   ├── errors.go
    │   ├── service.go
    │   └── csv.go
    └── store/
        ├── memory/memory.go     Store in a map
        └── jsonfile/jsonfile.go Store in a JSON file (embeds memory)
```

**Dependency direction** is the important part. Imports point **inwards**, towards the business rules:

```
cmd/inv ──────► internal/store/jsonfile ──► internal/store/memory
   │                     │                         │
   └───────────────────► internal/inventory ◄──────┘
```

`internal/inventory` imports **nothing** from the project. It doesn't know files, flags or terminals exist. That's why the same `Service` can run behind a CLI today, a web API in Phase 5, and a PostgreSQL store in Phase 6.

`internal/` means only code inside this module can import these packages (Lesson 12), so you can change them freely.

## **9. Phase 3 Capstone — `inv` v2**

Rebuild Lesson 19's inventory CLI with everything from Phase 3.

### **Requirements**

1. **Layout** as in Section 8: `internal/inventory` has no idea how data is stored
2. **`Store` interface** defined in `internal/inventory` (the consumer), with a **memory** and a **JSON-file** implementation; compile-time checks for both
3. **Errors** (Lesson 23):
   - sentinels `ErrNotFound`, `ErrDuplicate`
   - `*FieldError` (joined with `errors.Join` for several invalid fields)
   - `*StockError` with the numbers
   - `*LineError` with `Unwrap` for import problems
4. **Exit codes** from `errors.Is`/`As`: `0` ok, `1` unexpected, `2` usage, `3` not found, `4` not enough stock, `5` invalid data
5. **`import`** reads CSV from **stdin** (`io.Reader`), checks **every** line first, and adds **nothing** if any line is bad. It reports all bad lines at once
6. **`export`** writes CSV to an `io.Writer`; `run()` takes `stdin`, `stdout`, `stderr` as parameters
7. **`-dry-run`**: run any command, show the result, save nothing
8. The clock is **injected** (`func() time.Time`)
9. Saving is still atomic (temp file + rename), and the `Close` error is checked (Lesson 24)
10. IDs are never reused after a remove

### **Where each lesson is used**

| Lesson | In the capstone |
| ------ | --------------- |
| 20 Interfaces       | `inventory.Store`; two implementations; `var _ inventory.Store = (*Store)(nil)` |
| 21 `any` & assertions | `errors.As` (assertions through a chain); embedding in `jsonfile.Store` |
| 22 Reader/Writer    | `ImportCSV(io.Reader)`, `ExportCSV(io.Writer)`, `run(args, stdin, stdout, stderr)`, JSON encoder/decoder on files |
| 23 Errors           | sentinels, `FieldError`, `StockError`, `LineError` + `Unwrap`, `errors.Join`, `exitCode()` |
| 24 Defer            | `Flush` uses a named result + deferred `Close` check + rename; `defer f.Close()` in `Open` |
| 25 Generics         | `cmp.Or`, `cmp.Compare`, `slices.SortFunc`, `slices.Sorted(maps.Keys(...))`, `max` (and Exercise 4 adds your own `Repo[ID, T]`) |
| 26 Design           | consumer-side interface, constructor injection, return structs, embedding for reuse, `cmd/` + `internal/` |

### **Try it yourself first**

Suggested order:

1. `internal/inventory/product.go` and `errors.go` (copy `Money`, `Category` from Lesson 19 and add the error types)
2. The `Store` interface and `memory.Store`; check with `var _ inventory.Store = (*Store)(nil)`
3. `Service` with `Add`, `AdjustStock`, `Remove`, `List`, `Summary`
4. A tiny `cmd/demo` that uses the `Service` with `memory.New()`. If this works, your business logic is done **without any file code**
5. `jsonfile.Store` embedding `*memory.Store`, plus `Open` and `Flush`
6. `cmd/inv` with `run()`, `dispatch()` and `exitCode()`
7. `ExportCSV` / `ImportCSV` last

```
mkdir inventory && cd inventory
go mod init example.com/inventory
mkdir -p cmd/inv cmd/demo internal/inventory internal/store/memory internal/store/jsonfile
```

### **Reference solution**

<details>
<summary><b>internal/inventory/product.go</b> — domain types</summary>

```go
// Package inventory holds the business rules: products, validation,
// stock changes and reports. It knows nothing about files or the CLI.
package inventory

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

type ProductID int

// Money is an amount in paisa (1 taka = 100 paisa).
type Money int64

func (m Money) String() string {
	sign := ""
	if m < 0 {
		sign, m = "-", -m
	}
	return fmt.Sprintf("%s%d.%02d", sign, m/100, m%100)
}

// ParseMoney turns "1500" or "1500.50" into Money.
func ParseMoney(text string) (Money, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || f < 0 || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid price %q", text)
	}
	return Money(math.Round(f * 100)), nil
}

type Category string

const (
	CatElectronics Category = "electronics"
	CatFurniture   Category = "furniture"
	CatStationery  Category = "stationery"
	CatOther       Category = "other"
)

var Categories = []Category{CatElectronics, CatFurniture, CatStationery, CatOther}

func ParseCategory(text string) (Category, error) {
	c := Category(strings.ToLower(strings.TrimSpace(text)))
	for _, valid := range Categories {
		if c == valid {
			return c, nil
		}
	}
	return "", fmt.Errorf("invalid category %q", text)
}

type Product struct {
	ID        ProductID `json:"id"`
	Name      string    `json:"name"`
	Category  Category  `json:"category"`
	Price     Money     `json:"price"`
	Stock     int       `json:"stock"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (p Product) Value() Money { return p.Price * Money(p.Stock) }
```

</details>

<details>
<summary><b>internal/inventory/errors.go</b> — the error vocabulary</summary>

```go
package inventory

import (
	"errors"
	"fmt"
)

// Sentinel errors: callers check them with errors.Is.
var (
	ErrNotFound  = errors.New("product not found")
	ErrDuplicate = errors.New("product already exists")
)

// FieldError is one invalid input. Several are combined with errors.Join.
type FieldError struct {
	Field   string
	Problem string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Problem }

// StockError carries the numbers a caller needs to explain the problem.
type StockError struct {
	Product   string
	Available int
	Requested int
}

func (e *StockError) Error() string {
	return fmt.Sprintf("only %d of %q in stock, cannot remove %d", e.Available, e.Product, e.Requested)
}

// LineError points to one bad line of an import file and wraps the reason.
type LineError struct {
	Line int
	Err  error
}

func (e *LineError) Error() string { return fmt.Sprintf("line %d: %v", e.Line, e.Err) }
func (e *LineError) Unwrap() error { return e.Err }
```

</details>

<details>
<summary><b>internal/inventory/service.go</b> — Store interface + business rules</summary>

```go
package inventory

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Store is what the Service NEEDS from storage. It is defined here, where it
// is used, not next to the implementations (memory, jsonfile).
type Store interface {
	List() ([]Product, error)
	Get(id ProductID) (Product, error) // returns an error wrapping ErrNotFound
	Save(p Product) error              // insert or update
	Delete(id ProductID) error         // returns an error wrapping ErrNotFound
	NextID() (ProductID, error)
}

// Service holds the business rules. Its dependencies are passed in,
// so a test can give it a memory store and a fake clock.
type Service struct {
	store Store
	now   func() time.Time
}

func NewService(store Store, now func() time.Time) *Service {
	return &Service{store: store, now: now}
}

func validate(name string, price Money, stock int) error {
	var errs []error
	if strings.TrimSpace(name) == "" {
		errs = append(errs, &FieldError{"name", "is required"})
	}
	if price <= 0 {
		errs = append(errs, &FieldError{"price", "must be greater than 0"})
	}
	if stock < 0 {
		errs = append(errs, &FieldError{"stock", "cannot be negative"})
	}
	return errors.Join(errs...)
}

func (s *Service) Add(name string, cat Category, price Money, stock int) (Product, error) {
	name = strings.TrimSpace(name)
	if err := validate(name, price, stock); err != nil {
		return Product{}, err
	}
	all, err := s.store.List()
	if err != nil {
		return Product{}, err
	}
	for _, p := range all {
		if strings.EqualFold(p.Name, name) {
			return Product{}, fmt.Errorf("%q (id %d): %w", p.Name, p.ID, ErrDuplicate)
		}
	}
	id, err := s.store.NextID()
	if err != nil {
		return Product{}, err
	}
	p := Product{ID: id, Name: name, Category: cat, Price: price, Stock: stock, UpdatedAt: s.now()}
	return p, s.store.Save(p)
}

func (s *Service) AdjustStock(id ProductID, delta int) (Product, error) {
	p, err := s.store.Get(id)
	if err != nil {
		return Product{}, err
	}
	if p.Stock+delta < 0 {
		return Product{}, &StockError{Product: p.Name, Available: p.Stock, Requested: -delta}
	}
	p.Stock += delta
	p.UpdatedAt = s.now()
	return p, s.store.Save(p)
}

func (s *Service) Remove(id ProductID) (Product, error) {
	p, err := s.store.Get(id)
	if err != nil {
		return Product{}, err
	}
	return p, s.store.Delete(id)
}

type ListOptions struct {
	Category Category // "" = all
	MaxStock int      // -1 = no limit
	SortBy   string   // id, name, price, stock, value
	Desc     bool
}

var sorters = map[string]func(a, b Product) int{
	"id":    func(a, b Product) int { return cmp.Compare(a.ID, b.ID) },
	"name":  func(a, b Product) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) },
	"price": func(a, b Product) int { return cmp.Compare(a.Price, b.Price) },
	"stock": func(a, b Product) int { return cmp.Compare(a.Stock, b.Stock) },
	"value": func(a, b Product) int { return cmp.Compare(a.Value(), b.Value()) },
}

func (s *Service) List(opts ListOptions) ([]Product, error) {
	compare, ok := sorters[cmp.Or(opts.SortBy, "id")]
	if !ok {
		return nil, &FieldError{"sort", fmt.Sprintf("unknown column %q", opts.SortBy)}
	}
	all, err := s.store.List()
	if err != nil {
		return nil, err
	}
	out := []Product{}
	for _, p := range all {
		if opts.Category != "" && p.Category != opts.Category {
			continue
		}
		if opts.MaxStock >= 0 && p.Stock > opts.MaxStock {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Product) int {
		r := compare(a, b)
		if opts.Desc {
			r = -r
		}
		return cmp.Or(r, cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

type CategoryTotal struct {
	Category Category
	Products int
	Units    int
	Value    Money
}

func (s *Service) Summary() ([]CategoryTotal, error) {
	all, err := s.store.List()
	if err != nil {
		return nil, err
	}
	byCat := map[Category]*CategoryTotal{}
	for _, p := range all {
		t, ok := byCat[p.Category]
		if !ok {
			t = &CategoryTotal{Category: p.Category}
			byCat[p.Category] = t
		}
		t.Products++
		t.Units += p.Stock
		t.Value += p.Value()
	}
	out := make([]CategoryTotal, 0, len(byCat))
	for _, t := range byCat {
		out = append(out, *t)
	}
	slices.SortFunc(out, func(a, b CategoryTotal) int { return cmp.Compare(a.Category, b.Category) })
	return out, nil
}
```

</details>

<details>
<summary><b>internal/inventory/csv.go</b> — import/export through io.Reader / io.Writer</summary>

```go
package inventory

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
)

var csvHeader = []string{"name", "category", "price", "stock"}

// ExportCSV writes every product to w: a file, stdout, or a buffer in a test.
func (s *Service) ExportCSV(w io.Writer) error {
	all, err := s.store.List()
	if err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	cw.Write(csvHeader)
	for _, p := range all {
		cw.Write([]string{p.Name, string(p.Category), p.Price.String(), strconv.Itoa(p.Stock)})
	}
	cw.Flush()
	return cw.Error()
}

type importRow struct {
	name  string
	cat   Category
	price Money
	stock int
}

// ImportCSV reads products from r. It checks EVERY line first and adds
// nothing if any line is bad, so a broken file never half-imports.
func (s *Service) ImportCSV(r io.Reader) (int, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = len(csvHeader)
	records, err := cr.ReadAll()
	if err != nil {
		return 0, fmt.Errorf("read csv: %w", err)
	}
	if len(records) == 0 {
		return 0, nil
	}

	var rows []importRow
	var errs []error
	for i, rec := range records[1:] { // skip the header
		line := i + 2
		row, err := parseRow(rec)
		if err != nil {
			errs = append(errs, &LineError{Line: line, Err: err})
			continue
		}
		rows = append(rows, row)
	}
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}

	for i, row := range rows {
		if _, err := s.Add(row.name, row.cat, row.price, row.stock); err != nil {
			return i, &LineError{Line: i + 2, Err: err}
		}
	}
	return len(rows), nil
}

func parseRow(rec []string) (importRow, error) {
	cat, err := ParseCategory(rec[1])
	if err != nil {
		return importRow{}, err
	}
	price, err := ParseMoney(rec[2])
	if err != nil {
		return importRow{}, err
	}
	stock, err := strconv.Atoi(rec[3])
	if err != nil {
		return importRow{}, fmt.Errorf("invalid stock %q", rec[3])
	}
	if err := validate(rec[0], price, stock); err != nil {
		return importRow{}, err
	}
	return importRow{rec[0], cat, price, stock}, nil
}
```

</details>

<details>
<summary><b>internal/store/memory/memory.go</b> — Store in a map</summary>

```go
// Package memory is a Store that keeps products in a map.
// Used on its own for tests and -dry-run, and inside jsonfile.
package memory

import (
	"fmt"
	"maps"
	"slices"

	"example.com/inventory/internal/inventory"
)

type Store struct {
	products map[inventory.ProductID]inventory.Product
	nextID   inventory.ProductID
}

// New returns a concrete *Store ("return structs"), not an interface.
func New() *Store {
	return &Store{products: map[inventory.ProductID]inventory.Product{}, nextID: 1}
}

func (s *Store) List() ([]inventory.Product, error) {
	out := make([]inventory.Product, 0, len(s.products))
	for _, id := range slices.Sorted(maps.Keys(s.products)) {
		out = append(out, s.products[id])
	}
	return out, nil
}

func (s *Store) Get(id inventory.ProductID) (inventory.Product, error) {
	p, ok := s.products[id]
	if !ok {
		return inventory.Product{}, fmt.Errorf("id %d: %w", id, inventory.ErrNotFound)
	}
	return p, nil
}

func (s *Store) Save(p inventory.Product) error {
	s.products[p.ID] = p
	if p.ID >= s.nextID {
		s.nextID = p.ID + 1
	}
	return nil
}

func (s *Store) Delete(id inventory.ProductID) error {
	if _, ok := s.products[id]; !ok {
		return fmt.Errorf("id %d: %w", id, inventory.ErrNotFound)
	}
	delete(s.products, id)
	return nil
}

func (s *Store) NextID() (inventory.ProductID, error) {
	id := s.nextID
	s.nextID++
	return id, nil
}

// Snapshot and Restore let jsonfile save and load the whole state.
func (s *Store) Snapshot() (products []inventory.Product, nextID inventory.ProductID) {
	all, _ := s.List()
	return all, s.nextID
}

func (s *Store) Restore(products []inventory.Product, nextID inventory.ProductID) {
	clear(s.products)
	for _, p := range products {
		s.products[p.ID] = p
	}
	s.nextID = max(nextID, 1)
}

var _ inventory.Store = (*Store)(nil)
```

</details>

<details>
<summary><b>internal/store/jsonfile/jsonfile.go</b> — Store in a JSON file (embeds memory)</summary>

```go
// Package jsonfile is a Store backed by a JSON file. It embeds a memory
// store for all the Store methods and adds loading and saving.
package jsonfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"example.com/inventory/internal/inventory"
	"example.com/inventory/internal/store/memory"
)

type Store struct {
	*memory.Store // promoted: List, Get, Save, Delete, NextID
	path          string
}

type fileFormat struct {
	NextID   inventory.ProductID `json:"nextId"`
	Products []inventory.Product `json:"products"`
}

// Open loads path. A missing file means an empty inventory.
func Open(path string) (*Store, error) {
	s := &Store{Store: memory.New(), path: path}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := s.load(f); err != nil {
		return nil, fmt.Errorf("load %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) load(r io.Reader) error {
	var data fileFormat
	if err := json.NewDecoder(r).Decode(&data); err != nil {
		return err
	}
	s.Restore(data.Products, data.NextID)
	return nil
}

// Flush writes everything to a temp file, then renames it over the real file.
func (s *Store) Flush() (err error) {
	products, nextID := s.Snapshot()
	tmp := s.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp, s.path)
		}
	}()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(fileFormat{NextID: nextID, Products: products})
}

var _ inventory.Store = (*Store)(nil)
```

</details>

<details>
<summary><b>cmd/inv/main.go</b> — the CLI</summary>

```go
// Command inv is the CLI. It parses flags, calls the Service, and turns
// results and errors into output and exit codes. No business rules here.
package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"example.com/inventory/internal/inventory"
	"example.com/inventory/internal/store/jsonfile"
)

const usage = `inv — inventory manager

Usage:
  inv [-file PATH] [-dry-run] <command> [flags] [args]

Commands:
  add      -name NAME -category CAT -price PRICE [-stock N]
  list     [-category CAT] [-low N] [-sort id|name|price|stock|value] [-desc]
  stock    ID CHANGE
  remove   ID
  summary
  export            CSV to stdout
  import            CSV from stdin (all lines must be valid)

-dry-run runs the command but does not save any change.
`

var errUsage = errors.New("invalid usage")

func main() {
	err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "error:", oneLine(err))
	}
	os.Exit(exitCode(err))
}

// exitCode maps error KINDS to exit codes with errors.Is / errors.As.
func exitCode(err error) int {
	var (
		fieldErr *inventory.FieldError
		stockErr *inventory.StockError
	)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case errors.Is(err, inventory.ErrNotFound):
		return 3
	case errors.As(err, &stockErr):
		return 4
	case errors.As(err, &fieldErr), errors.Is(err, inventory.ErrDuplicate):
		return 5
	default:
		return 1
	}
}

// oneLine flattens errors.Join output ("a\nb") into "a; b".
func oneLine(err error) string {
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}

// run wires everything together. Its inputs and outputs are interfaces
// (io.Reader, io.Writer), so it can run against buffers instead of a terminal.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	global := flag.NewFlagSet("inv", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { fmt.Fprint(stderr, usage) }
	file := global.String("file", cmp.Or(os.Getenv("INV_FILE"), "inventory.json"), "data file")
	dryRun := global.Bool("dry-run", false, "do not save changes")
	if err := global.Parse(args); err != nil {
		return usageErr(err)
	}
	if global.NArg() == 0 {
		global.Usage()
		return fmt.Errorf("%w: no command", errUsage)
	}
	cmdName, rest := global.Arg(0), global.Args()[1:]

	store, err := jsonfile.Open(*file)
	if err != nil {
		return err
	}
	svc := inventory.NewService(store, func() time.Time { return time.Now().UTC().Truncate(time.Second) })

	changed, err := dispatch(svc, cmdName, rest, stdin, stdout, stderr)
	if err != nil || !changed {
		return err
	}
	if *dryRun {
		fmt.Fprintln(stderr, "(dry run: nothing saved)")
		return nil
	}
	return store.Flush()
}

func usageErr(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return err
	}
	return fmt.Errorf("%w: %v", errUsage, err)
}

func dispatch(svc *inventory.Service, name string, args []string, stdin io.Reader, out, errOut io.Writer) (changed bool, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)

	switch name {
	case "add":
		pname := fs.String("name", "", "product name")
		stock := fs.Int("stock", 0, "units in stock")
		var price inventory.Money
		cat := inventory.CatOther
		fs.Func("price", "unit price, e.g. 1500.50", func(s string) (err error) {
			price, err = inventory.ParseMoney(s)
			return err
		})
		fs.Func("category", "electronics, furniture, stationery, other", func(s string) (err error) {
			cat, err = inventory.ParseCategory(s)
			return err
		})
		if err := fs.Parse(args); err != nil {
			return false, usageErr(err)
		}
		p, err := svc.Add(*pname, cat, price, *stock)
		if err != nil {
			return false, err
		}
		fmt.Fprintf(out, "added #%d %s (%s) at %v, stock %d\n", p.ID, p.Name, p.Category, p.Price, p.Stock)
		return true, nil

	case "list":
		opts := inventory.ListOptions{}
		fs.IntVar(&opts.MaxStock, "low", -1, "only stock at or below N")
		fs.StringVar(&opts.SortBy, "sort", "id", "sort column")
		fs.BoolVar(&opts.Desc, "desc", false, "high to low")
		fs.Func("category", "only this category", func(s string) (err error) {
			opts.Category, err = inventory.ParseCategory(s)
			return err
		})
		if err := fs.Parse(args); err != nil {
			return false, usageErr(err)
		}
		products, err := svc.List(opts)
		if err != nil {
			return false, err
		}
		printProducts(out, products)
		return false, nil

	case "stock":
		if len(args) != 2 {
			return false, fmt.Errorf("%w: stock needs ID and CHANGE", errUsage)
		}
		id, err := parseID(args[0])
		if err != nil {
			return false, err
		}
		delta, err := strconv.Atoi(args[1])
		if err != nil || delta == 0 {
			return false, fmt.Errorf("%w: CHANGE must be a non-zero number", errUsage)
		}
		p, err := svc.AdjustStock(id, delta)
		if err != nil {
			return false, err
		}
		fmt.Fprintf(out, "#%d %s: stock is now %d\n", p.ID, p.Name, p.Stock)
		return true, nil

	case "remove":
		if len(args) != 1 {
			return false, fmt.Errorf("%w: remove needs one ID", errUsage)
		}
		id, err := parseID(args[0])
		if err != nil {
			return false, err
		}
		p, err := svc.Remove(id)
		if err != nil {
			return false, err
		}
		fmt.Fprintf(out, "removed #%d %s\n", p.ID, p.Name)
		return true, nil

	case "summary":
		totals, err := svc.Summary()
		if err != nil {
			return false, err
		}
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "CATEGORY\tPRODUCTS\tUNITS\tVALUE")
		for _, t := range totals {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%v\n", t.Category, t.Products, t.Units, t.Value)
		}
		return false, tw.Flush()

	case "export":
		return false, svc.ExportCSV(out)

	case "import":
		n, err := svc.ImportCSV(stdin)
		if err != nil {
			return false, fmt.Errorf("import (nothing was added): %w", err)
		}
		fmt.Fprintf(out, "imported %d products\n", n)
		return n > 0, nil
	}
	return false, fmt.Errorf("%w: unknown command %q", errUsage, name)
}

func parseID(s string) (inventory.ProductID, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%w: invalid id %q", errUsage, s)
	}
	return inventory.ProductID(n), nil
}

func printProducts(w io.Writer, products []inventory.Product) {
	if len(products) == 0 {
		fmt.Fprintln(w, "no products")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tCATEGORY\tPRICE\tSTOCK\tVALUE")
	for _, p := range products {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%v\t%d\t%v\n", p.ID, p.Name, p.Category, p.Price, p.Stock, p.Value())
	}
	tw.Flush()
}
```

</details>

<details>
<summary><b>cmd/demo/main.go</b> — the same Service, no files</summary>

```go
// Command demo uses the same Service with a memory store and a fixed clock:
// no files, no flags. This is how Phase 7's tests will use it.
package main

import (
	"errors"
	"fmt"
	"time"

	"example.com/inventory/internal/inventory"
	"example.com/inventory/internal/store/memory"
)

func main() {
	fixed := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	svc := inventory.NewService(memory.New(), func() time.Time { return fixed })

	p, _ := svc.Add("Laptop", inventory.CatElectronics, 7500000, 5)
	fmt.Println("added:", p.ID, p.Name, p.UpdatedAt.Format(time.RFC3339))

	_, err := svc.AdjustStock(p.ID, -9)
	var stockErr *inventory.StockError
	if errors.As(err, &stockErr) {
		fmt.Printf("stock check works: available=%d requested=%d\n", stockErr.Available, stockErr.Requested)
	}

	_, err = svc.Remove(42)
	fmt.Println("missing product is ErrNotFound:", errors.Is(err, inventory.ErrNotFound))
}
```

</details>

### **Build and run**

```
go vet ./...
go build -o inv ./cmd/inv
```

`./...` means "this package and every package below it".

Test files used below:

`good.csv`

```
name,category,price,stock
Desk,furniture,12000,2
A4 Paper,stationery,450,30
```

`bad.csv`

```
name,category,price,stock
Desk,furniture,12000,2
Pen,food,10,100
Lamp,other,abc,3
Stapler,stationery,250,-1
```

A session from an empty inventory:

```
$ ./inv add -name Laptop -category electronics -price 75000 -stock 5
added #1 Laptop (electronics) at 75000.00, stock 5

$ ./inv add -name "Office Chair" -category furniture -price 6000.5 -stock 12
added #2 Office Chair (furniture) at 6000.50, stock 12

$ ./inv add -name Mouse -category electronics -price 800 -stock 40
added #3 Mouse (electronics) at 800.00, stock 40

$ ./inv list -sort value -desc
ID  NAME          CATEGORY     PRICE     STOCK  VALUE
1   Laptop        electronics  75000.00  5      375000.00
2   Office Chair  furniture    6000.50   12     72006.00
3   Mouse         electronics  800.00    40     32000.00

$ ./inv -dry-run remove 1
removed #1 Laptop
(dry run: nothing saved)

$ ./inv list -low 5
ID  NAME    CATEGORY     PRICE     STOCK  VALUE
1   Laptop  electronics  75000.00  5      375000.00

$ ./inv remove 3
removed #3 Mouse

$ ./inv import < good.csv
imported 2 products

$ ./inv list
ID  NAME          CATEGORY     PRICE     STOCK  VALUE
1   Laptop        electronics  75000.00  5      375000.00
2   Office Chair  furniture    6000.50   12     72006.00
4   Desk          furniture    12000.00  2      24000.00
5   A4 Paper      stationery   450.00    30     13500.00

$ ./inv summary
CATEGORY     PRODUCTS  UNITS  VALUE
electronics  1         5      375000.00
furniture    2         14     96006.00
stationery   1         30     13500.00

$ ./inv export
name,category,price,stock
Laptop,electronics,75000.00,5
Office Chair,furniture,6000.50,12
Desk,furniture,12000.00,2
A4 Paper,stationery,450.00,30
```

Errors, each with its own exit code:

```
$ ./inv add -name "" -price 0 -stock -3
error: name: is required; price: must be greater than 0; stock: cannot be negative
$ echo $?
5

$ ./inv add -name laptop -category electronics -price 1
error: "Laptop" (id 1): product already exists
$ echo $?
5

$ ./inv stock 2 -20
error: only 12 of "Office Chair" in stock, cannot remove 20
$ echo $?
4

$ ./inv stock 9 1
error: id 9: product not found
$ echo $?
3

$ ./inv import < bad.csv
error: import (nothing was added): line 3: invalid category "food"; line 4: invalid price "abc"; line 5: stock: cannot be negative
$ echo $?
5

$ ./inv frob
error: invalid usage: unknown command "frob"
$ echo $?
2
```

Notice `bad.csv`'s first line (`Desk`) is valid, but it was **not** added: the import is all-or-nothing, and all three bad lines are reported together.

The demo, using the memory store and a fixed clock:

```
$ go run ./cmd/demo
added: 1 Laptop 2026-12-28T09:00:00Z
stock check works: available=5 requested=9
missing product is ErrNotFound: true
```

### **Design notes — read these**

- **`Store` lives in `inventory`, not in `memory` or `jsonfile`.** The service declares what it needs. The stores just happen to fit. Adding a PostgreSQL store in Phase 6 means writing one new package; `inventory` and `cmd/inv` don't change except for one line in `run()` that picks the store
- **`memory.New()` returns `*memory.Store`**, not `inventory.Store` ("return structs"). That's why `jsonfile` can call `Snapshot` and `Restore`, which aren't part of the interface
- **`jsonfile.Store` embeds `*memory.Store`** and only adds file handling, so the two can't drift apart
- **`-dry-run` cost one `if`**, because saving (`Flush`) is separate from changing (`Save`)
- **`cmd/demo` is the proof of the design**: business logic runs with no files, no flags and a fixed clock. Phase 7 turns this into real automated tests
- **Every error kind has one place where it becomes an exit code** (`exitCode`). Phase 5 adds a second place that turns the **same** errors into HTTP status codes
- **`ImportCSV` validates everything before adding anything** (Lesson 17's "check first, then change"). Phase 6 does this properly with a database transaction
- **Removed IDs are not reused**: `NextID` only moves forward, and it's saved in the file

## **10. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| An interface for every struct "for testability"          | Add one when a second implementation or a fake is actually needed |
| Interface defined next to its only implementation        | Define it where it's used, with only the needed methods |
| Constructors returning interfaces                        | Return `*Concrete`; let callers choose the interface |
| A 10-method interface where callers use 2                | Split it; accept the small one |
| `time.Now()`, `os.Open`, `rand` called deep inside business logic | Inject them (function or interface) |
| Business package importing the CLI, HTTP or storage packages | Dependencies point inwards; business code imports none of them |
| Each store inventing its own "not found" error           | Shared sentinel in the consumer's package; all stores wrap it |
| Using `interface{}`/`any` parameters to "stay flexible"  | A small named interface, or generics (Lesson 25) |
| Copy-pasting one implementation into another             | Embed and add what's different |

## **11. Practice exercises**

### **Exercise 1 — Find the pollution**

This code has an interface problem. Explain it using Sections 1, 2 and 4, then fix it:

```go
package email

type Sender interface {
	Send(to, subject, body string) error
	SendHTML(to, subject, html string) error
	Templates() []string
	SetTimeout(d time.Duration)
}

type smtpSender struct { /* ... */ }

func NewSender(host string) Sender { return &smtpSender{} }
```

The only user is a `signup` package that calls `Send` once.

### **Exercise 2 — Consumer interface**

Write a `restock` package with a function `Plan(src ???, minStock int) []RestockLine` that suggests how many units to order for each low-stock product. Choose the parameter type so that it accepts `*memory.Store`, `*jsonfile.Store`, **and** a three-line fake. Which methods does it need?

### **Exercise 3 — Inject randomness**

Add a `sku` field to products, generated like `ELE-7F3A` (category prefix + 4 random hex characters). Make the random part **injectable** so `cmd/demo` can produce predictable SKUs. Function type or interface? Why?

### **Exercise 4 — Generic store**

Rewrite `memory.Store` on top of a generic `Repo[ID cmp.Ordered, T any]` (Lesson 25's project). What stays product-specific, and what moves into the generic type? Does `inventory` need to change at all?

### **Exercise 5 — Read-only commands**

`list`, `summary` and `export` never change data. Give them a `ProductReader` (Section 3) instead of the full service or store, and make `run()` skip `Flush` for them **by type**, not with the `changed` flag. Which approach is clearer?

### **Exercise 6 — A third store**

Write `internal/store/csvfile`: a `Store` that saves to a CSV file instead of JSON. Use embedding like `jsonfile`. Add a global `-format json|csv` flag. How many lines of `internal/inventory` did you change? (The right answer is zero.)

### **Bonus — Audit log decorator**

Write `audit.Store`, a **decorator** (Lessons 17, 20, 21) that wraps any `inventory.Store` and writes a line to an `io.Writer` for every `Save` and `Delete`:

```
2026-12-28T09:00:00Z save #4 Desk stock=2
2026-12-28T09:01:12Z delete #3
```

Wire it in `run()` with an `-audit FILE` flag. Remember Lesson 21 Section 7B: what happens to `Flush` when you wrap a `*jsonfile.Store` in an `audit.Store`? How do you still call it?

## **Phase 3 — Completion**

**Interfaces, Error Handling & Generics**

# **7/7 Completed**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches ✅
- 22\. Standard Interfaces: `io.Reader` / `io.Writer` ✅
- 23\. Errors as Values ✅
- 24\. Defer, Panic & Recover ✅
- 25\. Generics ✅
- 26\. Interface Design + Capstone ✅

Next — **Phase 4: Concurrency**, starting with **Lesson 27: Goroutines**. Go's most famous feature: running thousands of tasks at the same time, cheaply. Everything you built in Phase 3 still applies, and you'll finally see why `recover` must live inside each goroutine and why the closure-based counters from Lesson 17 aren't safe yet.
