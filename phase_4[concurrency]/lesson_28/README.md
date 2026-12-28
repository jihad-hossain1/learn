# **Phase 4 — Concurrency**

## **Lesson 28: Synchronization — `WaitGroup`, `Mutex`, `RWMutex`, `Once`, `atomic`**

Phase 4

Lesson 28 of 33 (Phase 4: 2 of 7)

Intermediate → Advanced

Lesson 27 ended with a broken counter: 1000 goroutines doing `count++` gave 946, 964, 975, anything but 1000. This lesson gives you the tools from the `sync` and `sync/atomic` packages to fix that kind of bug, and to choose the right tool for each situation.

There are two big ways to coordinate goroutines in Go:

1. **Share memory, protect it with locks**: this lesson (`sync.Mutex`, `sync/atomic`)
2. **Don't share; pass data through channels**: Lesson 29

Go's famous saying is *"Don't communicate by sharing memory; share memory by communicating"*, which favours channels. But in practice, a mutex around a counter, cache or map is often the simplest correct answer. You need both.

Node.js comparison:

| Node.js                                          | Go                                          |
| ------------------------------------------------ | ------------------------------------------- |
| No locks needed: only one thread runs JS         | Shared data used by several goroutines needs a lock or atomic |
| `Promise.all` waits for tasks                    | `sync.WaitGroup`                             |
| A module-level `let cache` initialized once      | `sync.Once` / `sync.OnceValue`               |
| `Atomics.add` on a `SharedArrayBuffer` (rare)    | `atomic.Int64.Add` (common)                  |
| A race needs two async steps with an `await` between | A race needs no `await`: two goroutines can touch data **at the same instant** |

### **What you'll learn**

- `sync.WaitGroup` in depth: `Go` vs `Add`/`Done`, and its rules
- `sync.Mutex`: making "read-change-write" one step
- Protecting a struct's fields and a map; keeping critical sections small
- Deadlocks you can cause with a mutex
- Why a mutex must never be copied
- `sync.RWMutex` for read-heavy data
- `sync.Once`, `sync.OnceValue`, `sync.OnceFunc` for one-time setup
- `sync/atomic` for counters and flags, including `CompareAndSwap`
- Making Lesson 17's ID generator safe
- Choosing the right tool

## **1. `sync.WaitGroup` in depth**

Lesson 27 used `wg.Go(f)`. Here's what's inside. A `WaitGroup` is a **counter**:

| Method      | Effect |
| ----------- | ------ |
| `Add(n)`    | counter += n (before starting n goroutines) |
| `Done()`    | counter -= 1 (when a goroutine finishes) |
| `Wait()`    | blocks until the counter is 0 |
| `Go(f)`     | `Add(1)`, then runs `f` in a new goroutine that calls `Done()` when `f` returns (Go 1.25+) |

Before Go 1.25 you wrote this, and you'll see it in most existing code:

```go
var wg sync.WaitGroup
for i := range 3 {
	wg.Add(1) // BEFORE starting the goroutine
	go func() {
		defer wg.Done() // runs even if the goroutine returns early
		fmt.Println("old-style worker", i)
	}()
}
wg.Wait()
```

`wg.Go` does exactly this, with fewer ways to get it wrong. Prefer it in new code.

### **The rules (they all come from "it's a counter")**

1. **Call `Add` before `go`, not inside the goroutine.** If `Add` happens inside, `Wait` may run first, see 0, and return before the goroutine has even started. (`wg.Go` makes this impossible.)
2. **Every `Add(1)` needs exactly one `Done()`.** Use `defer wg.Done()` so early `return`s and panics still count down. Too many `Done` calls crash:

   ```
   panic: sync: negative WaitGroup counter
   ```

   Too few, and `Wait` blocks forever.
3. **Don't copy a WaitGroup.** Pass `*sync.WaitGroup` to functions (Section 5 explains why).
4. A WaitGroup can be **reused** after `Wait` returns, as Lesson 27's examples did.

## **2. `sync.Mutex` — one goroutine at a time**

Recall why `count++` broke: it's **read → add → write**, and two goroutines can interleave those steps. A **mutex** (*mutual exclusion* lock) makes a block of code run by **one goroutine at a time**:

| Method      | Effect |
| ----------- | ------ |
| `Lock()`    | wait until the mutex is free, then take it |
| `Unlock()`  | release it, so one waiting goroutine can take it |

The code between `Lock` and `Unlock` is called the **critical section**.

```go
type Counter struct {
	mu    sync.Mutex // protects count
	count int
}

func (c *Counter) Inc() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
}

func (c *Counter) Value() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}
```

```go
var c Counter // the zero value of a Mutex is ready to use: no constructor needed
var wg sync.WaitGroup
for range 1000 {
	wg.Go(c.Inc) // a method value (Lesson 20): a func() bound to &c
}
wg.Wait()
fmt.Println("count:", c.Value()) // count: 1000, every time
```

Conventions you'll see in every Go codebase:

- Put the mutex **next to the fields it protects**, usually just above them, with a comment `// protects count`
- `Lock` + `defer Unlock` on the next line, so every return path unlocks (Lesson 24)
- **Pointer receivers** on every method of a type that contains a mutex
- **Reads need the lock too.** `Value()` locks even though it only reads: reading while another goroutine writes is still a data race

### **Protecting a map**

Lesson 27 warned that concurrent map writes crash. With no lock:

```go
visits := map[string]int{}
for range 1000 {
	wg.Go(func() { visits["/"]++ })
}
```

```
fatal error: concurrent map writes
```

That's a **fatal error**, not a panic: `recover` can't catch it, and the program always dies. Wrap the map in a type with a mutex:

```go
type Visits struct {
	mu     sync.Mutex
	byPage map[string]int
}

func NewVisits() *Visits { return &Visits{byPage: map[string]int{}} }

func (v *Visits) Add(page string) {
	v.mu.Lock()
	v.byPage[page]++
	v.mu.Unlock()
}

// Snapshot returns a COPY, so callers can read it without holding the lock.
func (v *Visits) Snapshot() map[string]int {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make(map[string]int, len(v.byPage))
	for k, n := range v.byPage {
		out[k] = n
	}
	return out
}
```

```go
v := NewVisits()
pages := []string{"/", "/products", "/cart"}
for i := range 300 {
	wg.Go(func() { v.Add(pages[i%3]) })
}
wg.Wait()
fmt.Println(v.Snapshot()) // map[/:100 /cart:100 /products:100]
```

**Never return the internal map itself.** The caller would read it **without** the lock while other goroutines write to it: a race again. Return a copy (or `maps.Clone`, Lesson 18, inside the lock).

> The standard library also has `sync.Map`, a concurrent map. It's designed for two special cases (keys written once and read many times, or goroutines working on separate keys). For ordinary code, a plain map plus a mutex is simpler, type-safe and usually just as fast.

## **3. Keep critical sections small**

While one goroutine holds the lock, **every other goroutine that needs it waits**. So hold it for as little time as possible:

```go
// ✗ BAD: everyone waits while one customer's payment runs
s.mu.Lock()
if s.units > 0 {
	chargeCard()  // 1 second over the network, with the lock held!
	s.units--
}
s.mu.Unlock()

// ✓ GOOD: lock only for the check + update, do slow work outside
s.mu.Lock()
ok := s.units > 0
if ok {
	s.units-- // reserve now
}
s.mu.Unlock()

if ok {
	if err := chargeCard(); err != nil {
		s.Release() // payment failed: give the unit back (locks again, briefly)
	}
}
```

Rules of thumb:

- **No I/O while holding a lock**: no network calls, file writes, database queries, `time.Sleep`, or waiting on channels
- **But the check and the update must be in the same critical section.** Locking the check, unlocking, then locking again for the update brings the race right back (the project shows what happens)

## **4. Mutex deadlocks**

A Go `Mutex` is **not re-entrant**: a goroutine that holds the lock and calls `Lock` again **waits for itself**, forever.

```go
type Account struct {
	mu      sync.Mutex
	balance int
}

func (a *Account) Balance() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.balance
}

func (a *Account) Withdraw(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Balance() >= n { // Balance() tries to Lock again → waits forever
		a.balance -= n
	}
}
```

```
fatal error: all goroutines are asleep - deadlock!

goroutine 1 [sync.Mutex.Lock]:
...
```

Go detects that **every** goroutine is stuck and stops the program. (In a real server, other goroutines keep running, so this detection doesn't trigger: the stuck requests just hang. That's worse.)

**Fix:** a common pattern is a private, unlocked helper that public methods call **after** locking:

```go
func (a *Account) balanceLocked() int { return a.balance } // caller must hold a.mu

func (a *Account) Withdraw(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.balanceLocked() >= n {
		a.balance -= n
	}
}
```

Other deadlock causes, covered in Lesson 33: forgetting `Unlock` on one return path (use `defer`), and two goroutines locking two mutexes in **opposite orders**.

## **5. Never copy a mutex**

A mutex's state is its fields. Copy it, and you get a **second, unrelated** lock:

```go
func (c Counter) Inc() { // VALUE receiver: c is a copy, including c.mu
	c.mu.Lock()
	c.count++ // changes the copy's count
	c.mu.Unlock()
}
```

This compiles, the lock protects nothing, and the count stays `0` (the Lesson 20 value-receiver bug, plus a useless lock). `go vet` catches it:

```
./main.go:13:9: Inc passes lock by value: example.com/copylock.Counter contains sync.Mutex
```

The same applies to `WaitGroup`, `RWMutex`, `Once` and the atomic types. **Rules:** pointer receivers on types with a mutex, pass them as pointers, and run `go vet`.

## **6. `sync.RWMutex` — many readers, one writer**

If data is read far more often than it's written (a price list, a config, a cache), a plain mutex makes readers wait for **each other** for no reason. Reading at the same time is safe; only writing needs to be alone.

`sync.RWMutex` has two kinds of lock:

| Method                   | Who can hold it at the same time |
| ------------------------ | -------------------------------- |
| `RLock()` / `RUnlock()`  | **any number** of readers together (but no writer) |
| `Lock()` / `Unlock()`    | **one** writer alone (no readers, no other writers) |

```go
type PriceList struct {
	mu     sync.RWMutex
	prices map[string]int
}

func (p *PriceList) Get(sku string) (int, bool) {
	p.mu.RLock() // shared: other readers continue
	defer p.mu.RUnlock()
	price, ok := p.prices[sku]
	return price, ok
}

func (p *PriceList) Set(sku string, price int) {
	p.mu.Lock() // exclusive: waits for readers to finish
	defer p.mu.Unlock()
	p.prices[sku] = price
}
```

```go
pl := &PriceList{prices: map[string]int{"LAP-1": 75000}}
var reads atomic.Int64
for range 100 {
	wg.Go(func() {
		if _, ok := pl.Get("LAP-1"); ok {
			reads.Add(1)
		}
	})
}
wg.Go(func() { pl.Set("LAP-1", 72000) })
wg.Wait()

p, _ := pl.Get("LAP-1")
fmt.Println("reads:", reads.Load(), "price now:", p) // reads: 100 price now: 72000
```

Use `RWMutex` only when reads **clearly** dominate and the read section does some work. For tiny critical sections, a plain `Mutex` is often as fast or faster, because `RWMutex` has more bookkeeping. Start with `Mutex`; switch when profiling (Phase 8) says so.

**Never write while holding only `RLock`.** It compiles, and it's a race.

## **7. One-time setup: `sync.Once`, `OnceValue`, `OnceFunc`**

Some things should happen **exactly once**, no matter how many goroutines ask: loading config, connecting to a database, compiling templates.

```go
var once sync.Once
for range 3 {
	once.Do(func() { fmt.Println("setup runs once") })
}
// setup runs once
```

`once.Do(f)` runs `f` the first time; every later call does nothing. If several goroutines call it **at the same time**, one runs `f` and the others **wait** until it finishes, so nobody sees half-initialized data.

Most of the time you want the **result** of the setup. `sync.OnceValue` (Go 1.21+) wraps a function so it runs once and every caller gets the same result:

```go
var loads atomic.Int32

func loadConfig() map[string]string {
	loads.Add(1)
	time.Sleep(50 * time.Millisecond) // pretend to read a file
	return map[string]string{"currency": "BDT", "tax": "15"}
}

var getConfig = sync.OnceValue(loadConfig) // getConfig is a func() map[string]string

for range 100 {
	wg.Go(func() { _ = getConfig()["currency"] })
}
wg.Wait()
fmt.Println("loads:", loads.Load(), "currency:", getConfig()["currency"])
// loads: 1 currency: BDT  (and it took 50ms, not 100 × 50ms)
```

| Function                  | Returns | Use for |
| ------------------------- | ------- | ------- |
| `sync.OnceFunc(f)`        | `func()` | setup with no result |
| `sync.OnceValue(f)`       | `func() T` | one value (a config, a compiled regex) |
| `sync.OnceValues(f)`      | `func() (T, error)` | a value **and** an error, e.g. opening a connection |

These are generic functions (Lesson 25). If `f` panics, every later call panics with the same value.

A lazily-loaded package-level value like this is a good replacement for `init()` functions that do slow work at startup.

## **8. `sync/atomic` — lock-free counters and flags**

For a **single** number or flag, a whole mutex is more than you need. The `sync/atomic` package has types whose operations happen as **one indivisible step** in the CPU:

```go
var hits atomic.Int64 // zero value is ready to use
for range 1000 {
	wg.Go(func() { hits.Add(1) })
}
wg.Wait()
fmt.Println("hits:", hits.Load()) // hits: 1000
```

| Type                | Main methods |
| ------------------- | ------------ |
| `atomic.Int64`, `atomic.Int32`, `atomic.Uint64` | `Add`, `Load`, `Store`, `Swap`, `CompareAndSwap` |
| `atomic.Bool`       | `Load`, `Store`, `Swap`, `CompareAndSwap` |
| `atomic.Pointer[T]` | `Load`, `Store`, ... for a pointer (generic) |
| `atomic.Value`      | `Load`, `Store` for any value (older, non-generic) |

**Always** read with `Load()`. Reading the value directly would be a race (and these types are designed so you can't).

### **`CompareAndSwap`: "change it only if nobody else did"**

`CompareAndSwap(old, new)` sets the value to `new` **only if** it's currently `old`, and reports whether it did. That's an atomic "check and update". Exactly one goroutine can win:

```go
var state atomic.Int32 // 0 = idle, 1 = running
var won atomic.Int32
for range 10 {
	wg.Go(func() {
		if state.CompareAndSwap(0, 1) { // only the first one succeeds
			won.Add(1)
		}
	})
}
wg.Wait()
fmt.Println("winners:", won.Load()) // winners: 1
```

Use it for "start this background job only if it isn't already running".

### **Atomic or mutex?**

| Use `atomic` when...                              | Use a `Mutex` when...                              |
| ------------------------------------------------- | -------------------------------------------------- |
| One **independent** number or flag: counters, stats, IDs, "is running" | **Several** fields must change together (balance **and** history) |
| Each operation is a single step                   | You need "check, then update" over several values  |
|                                                   | Maps, slices, structs                              |

Two atomic variables updated one after the other are **not** atomic together. Another goroutine can see the first change without the second. When values belong together, use a mutex.

## **9. Lesson 17's ID generator, made safe**

Lesson 17's closure warned: *"This counter is not safe to call from several goroutines."* Now fix it:

```go
func idGenerator(prefix string) func() string {
	var next atomic.Int64
	return func() string {
		return fmt.Sprintf("%s-%04d", prefix, next.Add(1)) // Add returns the NEW value
	}
}
```

```go
next := idGenerator("ORD")
ids := make([]string, 500)
for i := range ids {
	wg.Go(func() { ids[i] = next() }) // 500 goroutines at once
}
wg.Wait()
// all 500 IDs are unique; next() now returns ORD-0501
```

Note it's `next.Add(1)` **and use its return value**, not `next.Add(1)` followed by `next.Load()`. Between those two calls another goroutine could add too, and two callers would get the same ID.

## **10. Choosing the right tool**

| Situation                                              | Tool |
| ------------------------------------------------------ | ---- |
| Wait for a group of goroutines to finish               | `sync.WaitGroup` (`wg.Go`) |
| Each goroutine produces its own result                 | Pre-sized slice, one index each (Lesson 27): **no lock needed** |
| A single counter, flag or ID                           | `sync/atomic` |
| Several fields, a map, a "check then update"           | `sync.Mutex` |
| The same, read far more than written                   | `sync.RWMutex` (after measuring) |
| Expensive setup, done once, on first use               | `sync.OnceValue` / `OnceValues` / `OnceFunc` |
| Passing work or results **between** goroutines, pipelines, cancellation | Channels, `select`, `context` (Lessons 29–31) |

And always: **`go vet`** (copied locks) and **`go run -race` / `go test -race`** (races).

## **11. Practical project — Flash sale**

50 laptops, 200 customers clicking "Buy" at the same moment. Each purchase reserves a unit, then spends 1ms on an address check and payment. Every 20th card is declined, and its unit goes back on sale.

Round 1 has **no lock**. Round 2 uses a mutex for the stock, atomics for statistics and order IDs, and `sync.OnceValue` for the sale config.

```go
package main

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

var ErrSoldOut = errors.New("sold out")

// =====================================================================
// 1. UNSAFE stock: check and update are separate steps, no lock
// =====================================================================

type UnsafeStock struct {
	units int
}

func (s *UnsafeStock) Buy() error {
	if s.units <= 0 { // step 1: check
		return ErrSoldOut
	}
	time.Sleep(time.Millisecond) // e.g. validating the delivery address
	s.units--                    // step 2: update (others may have bought meanwhile!)
	return nil
}

// =====================================================================
// 2. SAFE stock: a mutex makes "check + update" one step
// =====================================================================

type Stock struct {
	mu    sync.Mutex // protects units
	units int
}

func (s *Stock) Reserve() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.units <= 0 {
		return ErrSoldOut
	}
	s.units--
	return nil
}

func (s *Stock) Release() { // give a unit back (e.g. payment failed)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.units++
}

func (s *Stock) Units() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.units
}

// =====================================================================
// Shared helpers: atomic counters, one-time config, order IDs
// =====================================================================

// Stats are simple counters: atomic is enough, no mutex needed.
type Stats struct {
	Sold, SoldOut, PaymentFailed atomic.Int64
}

var configLoads atomic.Int32

// saleConfig is loaded once, however many goroutines ask for it.
var saleConfig = sync.OnceValue(func() map[string]int {
	configLoads.Add(1) // pretend to read a file
	return map[string]int{"maxPerCustomer": 1}
})

var orderSeq atomic.Int64

func nextOrderID() string { return fmt.Sprintf("ORD-%04d", orderSeq.Add(1)) }

// =====================================================================
// The safe buy flow: short critical section, slow work outside the lock
// =====================================================================

func buy(customer int, stock *Stock, stats *Stats) (orderID string, err error) {
	_ = saleConfig()["maxPerCustomer"]

	if err := stock.Reserve(); err != nil { // locked for microseconds only
		stats.SoldOut.Add(1)
		return "", err
	}

	time.Sleep(time.Millisecond) // address check + payment: NOT under the lock
	if customer%20 == 0 {        // every 20th card is declined
		stock.Release() // put the unit back for someone else
		stats.PaymentFailed.Add(1)
		return "", errors.New("payment declined")
	}

	stats.Sold.Add(1)
	return nextOrderID(), nil
}

func main() {
	const laptops, customers = 50, 200
	var wg sync.WaitGroup

	// --- Round 1: no lock ---
	unsafe := &UnsafeStock{units: laptops}
	var unsafeSold atomic.Int64
	for range customers {
		wg.Go(func() {
			if unsafe.Buy() == nil {
				unsafeSold.Add(1)
			}
		})
	}
	wg.Wait()
	fmt.Printf("WITHOUT lock: %d laptops, %d sold, stock now %d  ← oversold!\n",
		laptops, unsafeSold.Load(), unsafe.units)

	// --- Round 2: mutex + atomic + OnceValue ---
	stock := &Stock{units: laptops}
	stats := &Stats{}
	orders := make([]string, customers) // one slot per customer (Lesson 27)

	for c := range customers {
		wg.Go(func() {
			if id, err := buy(c+1, stock, stats); err == nil {
				orders[c] = id
			}
		})
	}
	wg.Wait()

	unique := map[string]bool{}
	for _, id := range orders {
		if id != "" {
			unique[id] = true
		}
	}

	fmt.Printf("WITH lock:    %d laptops, %d sold, stock now %d\n", laptops, stats.Sold.Load(), stock.Units())
	fmt.Printf("  sold out: %d, payment failed: %d, total: %d customers\n",
		stats.SoldOut.Load(), stats.PaymentFailed.Load(),
		stats.Sold.Load()+stats.SoldOut.Load()+stats.PaymentFailed.Load())
	fmt.Printf("  order IDs: ORD-0001 … ORD-%04d, config loaded %d time(s)\n", orderSeq.Load(), configLoads.Load())

	// The exact numbers change from run to run. These rules must ALWAYS hold:
	fmt.Println("checks:")
	fmt.Println("  sold + left == laptops:     ", stats.Sold.Load()+int64(stock.Units()) == laptops)
	fmt.Println("  every customer got an answer:", stats.Sold.Load()+stats.SoldOut.Load()+stats.PaymentFailed.Load() == customers)
	fmt.Println("  one unique order ID per sale:", len(unique) == int(stats.Sold.Load()))
}
```

### **Run the project**

```
go run .
```

Output (one run):

```
WITHOUT lock: 50 laptops, 200 sold, stock now -150  ← oversold!
WITH lock:    50 laptops, 48 sold, stock now 2
  sold out: 150, payment failed: 2, total: 200 customers
  order IDs: ORD-0001 … ORD-0048, config loaded 1 time(s)
checks:
  sold + left == laptops:      true
  every customer got an answer: true
  one unique order ID per sale: true
```

Run it a few times. **Without the lock**, it sells about **200 laptops out of 50**, and the stock ends up around −150. **With the lock**, the exact numbers change a little each run (sold 47–49, depending on how many reserved customers had their card declined and whether anyone was still trying when the unit came back), but the three **checks** are `true` every time.

### **What did we practice?**

- **The oversell bug**: `UnsafeStock.Buy` checks, waits 1ms, then updates. Every customer passes the check before anyone updates. That's the "check then update in separate steps" race from Section 3, at its worst
- **`Stock.Reserve`** puts the check and the update in **one** critical section, so overselling is impossible
- **The slow part (payment) runs outside the lock**, so 200 customers are served in about the time of one payment, not 200 × 1ms
- **`Release`** puts a unit back when payment fails: a second short critical section, not a lock held across the payment
- **`atomic.Int64` for statistics** (three independent counters) and for **order IDs** (`orderSeq.Add(1)`'s return value)
- **`sync.OnceValue`**: 200 goroutines call `saleConfig()`, and it loads once
- **Invariants instead of exact numbers**: with concurrency, timing varies, so you check rules that must always hold (`sold + left == laptops`). Phase 7's tests for concurrent code work the same way
- **Pre-sized `orders` slice**, one slot per customer (Lesson 27), with no lock needed

Run `go run -race .`: the race detector reports races, all in `UnsafeStock.Buy` (`s.units--`, line 26). That's the point of Round 1. The `Stock` code has none.

## **12. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Locking writes but not reads                             | Reads need the lock (or `RLock`) too |
| Check under one lock, update under another               | Check and update in the **same** critical section |
| Slow I/O (network, disk, sleep) while holding a lock     | Do it before or after; lock only the shared-data part |
| Calling a locking method from another locking method (self-deadlock) | Private `xxxLocked()` helpers, called with the lock held |
| Forgetting to `Unlock` on an early return                | `Lock()` then `defer Unlock()` |
| Value receivers / copying a struct with a mutex          | Pointer receivers; `go vet` |
| Returning the internal map/slice from a locked type      | Return a copy |
| `wg.Add(1)` inside the goroutine                         | `Add` before `go`, or `wg.Go` |
| Reading an atomic value directly / mixing atomic and plain access | Always `Load` / `Store` / `Add` |
| Two related values in two atomics                        | A mutex around both |
| `sync.Map` for everything                                | Map + mutex, unless you've measured a need |

## **13. Practice exercises**

### **Exercise 1 — Bank account**

Write `Account` with `Deposit(n)`, `Withdraw(n) error` (fails if not enough money) and `Balance()`. Run 1000 goroutines: 500 deposit 10, 500 withdraw 10, from a starting balance of 1000. The final balance must be exactly 1000, under `-race`. Then add `Transfer(to *Account, n int) error` and think about what happens if two goroutines transfer A→B and B→A at the same time (Lesson 33 has the answer).

### **Exercise 2 — Safe cache**

Make Lesson 25 Exercise 4's `Cache[K, V]` safe for concurrent use with an `RWMutex`. `Get` uses `RLock`; `Set` and the expiry cleanup use `Lock`. Hammer it with 100 readers and 10 writers under `-race`.

### **Exercise 3 — Rate limiter**

Make Lesson 17's `allowN(max int) func() bool` safe for concurrent use **without a mutex**, using `atomic.Int64` and its `Add` return value. Start 100 goroutines calling it with `max = 10`. Exactly 10 must get `true`.

### **Exercise 4 — Lazy database connection**

Write `var getDB = sync.OnceValues(func() (*FakeDB, error) {...})` where opening the fake DB takes 100ms and fails if an environment variable is missing. Call it from 50 goroutines. How many times does it open? What do all 50 callers get when it fails?

### **Exercise 5 — Find the bugs**

This type has **three** concurrency bugs. Find them (use `go vet` and `-race`), explain each, and fix them:

```go
type Inventory struct {
	mu    sync.Mutex
	stock map[string]int
}

func (inv Inventory) Add(sku string, n int) {
	inv.mu.Lock()
	inv.stock[sku] += n
	inv.mu.Unlock()
}

func (inv *Inventory) Get(sku string) int {
	return inv.stock[sku]
}

func (inv *Inventory) All() map[string]int {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	return inv.stock
}
```

### **Exercise 6 — Upgrade the capstone store**

Make Lesson 26's `memory.Store` safe for concurrent use: add a mutex, protect every method, and make `NextID` + `Save` safe when many goroutines add products at once. Test it by adding 1000 products from 1000 goroutines: there must be exactly 1000 products with 1000 different IDs. (Phase 5's web server will call it from many goroutines, so this matters.)

### **Bonus — Extend the flash sale**

1. Limit each customer to `maxPerCustomer` units (from the config), tracking purchases in a `map[int]int` protected by the **same** mutex as the stock. Why the same one?
2. Add a `Stats.Snapshot()` that returns all three counters as a plain struct. Is reading three atomics one after another a consistent snapshot? What would you change if it must be?
3. Replace `time.Sleep` in `buy` with a random 1–5ms delay, and check that the invariants still hold over 100 runs (a loop in `main`)

## **Phase 4 progress**

**Concurrency**

# **2/7**

- 27\. Goroutines ✅
- 28\. Synchronization ✅
- 29\. Channels
- 30\. `select`
- 31\. `context`
- 32\. Concurrency Patterns
- 33\. Concurrency Bugs + Phase 4 capstone

Next lesson — **Lesson 29: Channels**: the other way to coordinate goroutines. Instead of protecting shared data, goroutines **send** values to each other: unbuffered and buffered channels, closing, `range` over a channel, directional channel types, and who owns a channel. You'll rebuild the price checker so results arrive as soon as each supplier answers.
