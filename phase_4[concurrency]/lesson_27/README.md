# **Phase 4 — Concurrency**

## **Lesson 27: Goroutines**

Phase 4

Lesson 27 of 33 (Phase 4: 1 of 7)

Intermediate → Advanced

Concurrency is the feature Go is most famous for. A web server handling 10,000 users at once, a crawler fetching 500 pages in parallel, a worker processing a queue: in Go these are ordinary programs, because starting a concurrent task costs one keyword, `go`.

This lesson covers **goroutines**: what they are, how to start them, how to wait for them, why they're so cheap, and the two dangers you must know from day one (data races, and panics). The next lessons add the tools to coordinate them: `sync` (28), channels (29), `select` (30), `context` (31), patterns (32) and common bugs (33).

Node.js comparison. This one matters, because the models are very different:

| Node.js                                              | Go                                             |
| ---------------------------------------------------- | ---------------------------------------------- |
| **One** thread runs your JavaScript                  | Goroutines run on **all CPU cores**            |
| Concurrency through `async`/`await` and the event loop | Concurrency through goroutines; code looks normal and **blocking** |
| `await fetch(url)`: you must mark async code         | `http.Get(url)`: no special syntax; only the goroutine waits |
| `Promise.all([a(), b(), c()])`                       | three `wg.Go(...)` + `wg.Wait()`               |
| A CPU-heavy loop blocks every request                | A CPU-heavy goroutine uses one core; others keep running |
| Worker threads for parallel CPU work (heavy)         | Just more goroutines (cheap)                   |
| Shared state is safe (one thread)                    | Shared state needs protection (**data races**) |

The last row is the price of real parallelism. Most of Phase 4 is about paying it safely.

### **What you'll learn**

- Concurrency vs parallelism
- Starting goroutines with `go`
- Why `main` doesn't wait, and why `time.Sleep` is not the fix
- Waiting properly with `sync.WaitGroup` (`wg.Go` + `wg.Wait`)
- Goroutines with closures and loop variables
- Collecting results safely: one slot per goroutine
- How cheap goroutines are, and how the scheduler runs them (G, M, P)
- `GOMAXPROCS`, and I/O-bound vs CPU-bound work
- Data races and `go run -race`
- Panics in goroutines

## **1. Concurrency vs parallelism**

- **Concurrency**: **dealing with** many things at once. Tasks are in progress at the same time, maybe taking turns on one CPU
- **Parallelism**: **doing** many things at once. Tasks literally run at the same moment on different CPU cores

A chef with three dishes on the stove, switching between them while each simmers, is **concurrent**. Three chefs each cooking one dish are **parallel**.

Go gives you **concurrency** with goroutines. The Go runtime then runs them in **parallel** on as many cores as you have. You write the concurrent structure; the parallelism comes for free.

Concurrency helps in two different situations:

| Work type     | What's slow            | Concurrency helps because...               | Example |
| ------------- | ---------------------- | ------------------------------------------ | ------- |
| **I/O-bound** | Waiting for the network, disk, database | while one task waits, others run; even **one** core is enough | calling 5 APIs, serving many HTTP requests |
| **CPU-bound** | Computing              | tasks run on **several** cores at once     | hashing files, resizing images |

Most backend work is I/O-bound. That's why Go servers handle so many users with so few machines.

## **2. Starting a goroutine: `go`**

Put `go` before a function call, and that call runs **concurrently**, in a new goroutine. The current code doesn't wait for it:

```go
func sayHello(name string) {
	fmt.Println("hello,", name)
}

func main() {
	go sayHello("Rahim")
	go sayHello("Nadia")
	fmt.Println("main is done")
}
```

```
main is done
```

The hellos never printed! Here's why:

- `main` itself runs in a goroutine, the **main goroutine**
- `go sayHello(...)` only **starts** the goroutine, then `main` continues immediately
- When `main` returns, the **program ends**, and every other goroutine is stopped mid-way, without warning

So the two goroutines didn't get a chance to run. **The program never waits for goroutines on its own. You must wait for them.**

### **`time.Sleep` is not the fix**

You'll see tutorials "fix" this with `time.Sleep(time.Second)` at the end of `main`. Don't:

- If the work takes longer than the sleep, it's still cut off
- If it's faster, you waste time waiting
- It's a guess, not a guarantee. It works on your laptop and fails on a busy server

You need a way to wait for **exactly** the moment the goroutines are done.

## **3. Waiting with `sync.WaitGroup`**

A `sync.WaitGroup` counts running goroutines. `wg.Wait()` blocks until all of them have finished. Lesson 28 covers it in depth; for now you need two methods:

| Method        | What it does |
| ------------- | ------------ |
| `wg.Go(f)`    | starts `f` in a new goroutine and counts it (Go 1.25+) |
| `wg.Wait()`   | waits until every goroutine started with `wg.Go` has returned |

```go
func fetch(name string, delay time.Duration) {
	time.Sleep(delay) // pretend this is a network call
	fmt.Printf("%-8s done after %v\n", name, delay)
}

func main() {
	start := time.Now()
	fetch("users", 300*time.Millisecond)
	fetch("orders", 200*time.Millisecond)
	fetch("stock", 100*time.Millisecond)
	fmt.Println("sequential:", time.Since(start).Round(10*time.Millisecond))

	start = time.Now()
	var wg sync.WaitGroup
	wg.Go(func() { fetch("users", 300*time.Millisecond) })
	wg.Go(func() { fetch("orders", 200*time.Millisecond) })
	wg.Go(func() { fetch("stock", 100*time.Millisecond) })
	wg.Wait()
	fmt.Println("concurrent:", time.Since(start).Round(10*time.Millisecond))
}
```

```
users    done after 300ms
orders   done after 200ms
stock    done after 100ms
sequential: 600ms
stock    done after 100ms
orders   done after 200ms
users    done after 300ms
concurrent: 300ms
```

- **Sequential** takes the **sum** of the waits: 300 + 200 + 100 = 600ms
- **Concurrent** takes the **longest** wait: 300ms. All three waits overlap
- The concurrent results arrive in **completion order** (fastest first), not start order

This is `Promise.all` in Go, except `fetch` is a normal function: no `async`, no `await`. The goroutine is what makes it concurrent, not the function.

> You may see older code using `wg.Add(1)`, `go func() { defer wg.Done(); ... }()`. That does the same as `wg.Go`, which was added in Go 1.25. Lesson 28 explains both.

## **4. Goroutines and closures**

`wg.Go` takes a `func()`, so you'll usually pass a **closure** (Lesson 17) that calls your real function with arguments.

### **Loop variables are safe (Go 1.22+)**

```go
for i := range 3 {
	wg.Go(func() { fmt.Println("worker", i) })
}
wg.Wait()
```

```
worker 2
worker 0
worker 1
```

Each iteration has its **own** `i` (Lesson 17 Section 7), so every goroutine sees a different number. The **order is random**: goroutines run whenever the scheduler decides. Never assume an order.

Before Go 1.22 (`go 1.21` or older in `go.mod`), all three goroutines shared one `i` and often printed `3 3 3`. This was the most common goroutine bug in Go's history, and you'll still see the old workaround `i := i` in older code.

### **Variables declared outside the loop are still shared**

A closure captures **variables**, not values. Every goroutine that uses a variable from outside the loop is touching the **same** variable at the same time. That's the data race in Section 7.

## **5. Collecting results: one slot per goroutine**

Goroutines can't `return` a value to you: `go f()` throws away `f`'s results. The simplest safe way to collect results is to **give each goroutine its own slot** in a slice made in advance:

```go
results := make([]int, 5) // length 5: slots 0..4 exist before any goroutine starts
for i := range results {
	wg.Go(func() {
		results[i] = i * i // goroutine i writes ONLY results[i]
	})
}
wg.Wait() // after this, every slot is filled
fmt.Println(results) // [0 1 4 9 16]
```

This is safe because:

- no two goroutines write the **same** element
- nobody **reads** the slice until `wg.Wait()` returns
- the slice was created **before** the goroutines started, and is never `append`ed to

`append` from several goroutines is **not** safe: it changes the slice header (Lesson 18), which everyone shares. Same for writing to a **map** from several goroutines: Go detects it and crashes with `fatal error: concurrent map writes`. Lesson 28 (mutex) and Lesson 29 (channels) give you tools for those cases.

## **6. Goroutines are cheap**

A goroutine is **not** an operating-system thread. It starts with a tiny stack (about 2 KB) that grows only if needed, and the Go runtime manages it. Let's start 100,000:

```go
fmt.Println("CPUs:", runtime.NumCPU(), "GOMAXPROCS:", runtime.GOMAXPROCS(0))
fmt.Println("goroutines at start:", runtime.NumGoroutine())

const n = 100_000
var wg sync.WaitGroup
release := make(chan struct{}) // a channel (Lesson 29): goroutines wait on it
start := time.Now()
for range n {
	wg.Go(func() { <-release }) // each goroutine waits until release is closed
}
fmt.Println("goroutines running:", runtime.NumGoroutine())
fmt.Printf("started %d goroutines in %v\n", n, time.Since(start).Round(time.Millisecond))

close(release) // let them all finish
wg.Wait()
fmt.Println("goroutines at end:", runtime.NumGoroutine())
```

```
CPUs: 12 GOMAXPROCS: 12
goroutines at start: 1
goroutines running: 100001
started 100000 goroutines in 183ms
memory used: about 260 MB (2.7 KB each)
goroutines at end: 1
```

(The full program in your `main.go` also measures memory with `runtime.ReadMemStats`; your numbers will differ.)

100,000 goroutines started in under a fifth of a second, at about 2.7 KB each. 100,000 operating-system threads would need gigabytes of memory, and most systems wouldn't allow that many. That's why a Go web server can simply start **one goroutine per request**, which is exactly what `net/http` does (Phase 5).

`runtime.NumGoroutine()` counts goroutines, including `main`. It's a useful number to watch: if it keeps growing in a long-running server, goroutines are **leaking** (Lesson 33).

## **7. How goroutines run: the scheduler (G, M, P)**

You don't need to manage this, but a simple picture helps you reason about performance:

```
   G G G G G G G G G G G      G = goroutine (your code; thousands of them)
        │       │
      ┌─┴─┐   ┌─┴─┐
      │ P │   │ P │   ...     P = processor: a "slot" to run Go code
      └─┬─┘   └─┬─┘               (GOMAXPROCS of them, default = number of CPU cores)
        │       │
      ┌─┴─┐   ┌─┴─┐
      │ M │   │ M │   ...     M = machine: an operating-system thread
      └─┬─┘   └─┬─┘
       CPU     CPU
```

- Each **P** has a queue of goroutines waiting to run. A thread (**M**) attached to a P runs them one by one
- When a goroutine **waits** (network, `time.Sleep`, a channel, a lock), it's parked, and the P immediately runs another goroutine. Waiting costs no CPU
- An idle P **steals** work from a busy P's queue, so all cores stay busy
- Long-running goroutines are **pre-empted** (paused) every few milliseconds so others get a turn

### **`GOMAXPROCS` and CPU-bound work**

`GOMAXPROCS` is the number of P's: how many goroutines can run **at the same instant**. The default is the number of CPU cores (and, since Go 1.25, it also respects container CPU limits in Docker/Kubernetes).

For CPU-bound work, more cores really helps. Here are 8 heavy hashing jobs on a 12-core machine:

```go
func work(seed int) [32]byte {
	sum := sha256.Sum256([]byte{byte(seed)})
	for range 300_000 {
		sum = sha256.Sum256(sum[:])
	}
	return sum
}
```

```
CPUs 12: sequential 270ms, concurrent 40ms, speed-up 7.1x
GOMAXPROCS=1: concurrent 270ms
```

- Concurrent on 12 cores: about **7× faster** (8 jobs, close to the ideal 8×)
- With `runtime.GOMAXPROCS(1)`, the same goroutines take turns on **one** core: no faster than sequential

So for **CPU-bound** work, concurrency only helps up to the number of cores. For **I/O-bound** work (Section 3), it helps even on one core, because goroutines spend their time waiting, not computing.

You'll rarely change `GOMAXPROCS`. The default is right for almost every program.

## **8. Data races**

Here is the danger. 1000 goroutines each add 1 to a shared counter:

```go
count := 0
var wg sync.WaitGroup
for range 1000 {
	wg.Go(func() { count++ })
}
wg.Wait()
fmt.Println("count:", count)
```

Run it three times:

```
count: 946
count: 964
count: 975
```

Never 1000, and different every time. `count++` looks like one step, but it's three: **read** `count`, **add 1**, **write** it back. Two goroutines can both read 41, both compute 42, and both write 42: one increment is lost.

This is a **data race**: two goroutines access the same memory at the same time, and at least one of them writes. A data race is a bug, even if the result *looks* right on your machine. The behaviour is undefined, and it can fail differently on another machine, under load, or once a month in production.

### **The race detector: `-race`**

Go has a built-in tool that catches races **while the program runs**:

```
go run -race .
```

```
==================
WARNING: DATA RACE
Read at 0x00c0000141a8 by goroutine 11:
  main.main.func1()
      /home/you/demo/main.go:12 +0x2e
  sync.(*WaitGroup).Go.func1()
      /usr/local/go/src/sync/waitgroup.go:239 +0x5d

Previous write at 0x00c0000141a8 by goroutine 14:
  main.main.func1()
      /home/you/demo/main.go:12 +0x44
  sync.(*WaitGroup).Go.func1()
  ...
==================
count: 607
Found 2 data race(s)
```

It names the line (`main.go:12`, the `count++`: a read at `+0x2e` and a write at `+0x44` of the same statement) and the goroutines involved. Rules for using it:

- Use `-race` with `go run`, `go test` and `go build` whenever you work on concurrent code. It slows the program down (about 2–10×), so it's for development and tests, not production builds
- It only finds races that **actually happen** during that run. Run your tests with `-race` regularly (Phase 7 adds this to CI)
- The per-slot `results[i]` pattern from Section 5 runs **clean** under `-race`. The project below is checked with it too

How to fix the counter is **Lesson 28** (`sync.Mutex`, `sync/atomic`). For now, the rule: **never let two goroutines touch the same variable, slice element or map unless at least one of the Phase 4 tools protects it.**

## **9. Panics in goroutines**

Lesson 24 said `recover` only catches panics in **its own** goroutine. Here's the proof:

```go
func main() {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("main recovered:", r) // never runs
		}
	}()

	var wg sync.WaitGroup
	wg.Go(func() {
		var m map[string]int
		m["x"] = 1 // panic inside the goroutine
	})
	wg.Wait()
	fmt.Println("never printed")
}
```

```
panic: assignment to entry in nil map

goroutine 7 [running]:
main.main.func2()
	/home/you/demo/main.go:18 +0x28
sync.(*WaitGroup).Go.func1()
	/usr/local/go/src/sync/waitgroup.go:239 +0x4a
created by sync.(*WaitGroup).Go in goroutine 1
	/usr/local/go/src/sync/waitgroup.go:237 +0x73
$ echo $?
2
```

`main`'s `recover` did nothing, and the **whole program crashed** (exit code 2). The trace even says where the goroutine was `created by`.

In a server, that means one buggy request could take down every user's connection. **Any goroutine that might panic must recover inside itself:**

```go
wg.Go(func() {
	defer func() {
		if r := recover(); r != nil {
			log.Println("task panicked:", r)
		}
	}()
	riskyWork()
})
```

The project below does this with a helper.

## **10. Practical project — Price check across suppliers**

A shop wants the cheapest price for a laptop from five suppliers. Each supplier's API takes a different time to answer. One doesn't stock the item, and one has a buggy client library that **panics**.

Compare asking them one by one with asking all at once.

```go
package main

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// ===== Fake suppliers =====

type Supplier struct {
	Name    string
	Latency time.Duration // how long its API takes to answer
	Price   int           // taka; 0 means "doesn't sell it"
	Broken  bool          // its client library has a bug (panics)
}

var ErrNotStocked = errors.New("not stocked")

// quote pretends to call the supplier's API.
func quote(s Supplier, sku string) (int, error) {
	time.Sleep(s.Latency) // the network wait
	if s.Broken {
		var cache map[string]int
		cache[sku] = 1 // BUG in this supplier's client: nil map
	}
	if s.Price == 0 {
		return 0, fmt.Errorf("%s: %s %w", s.Name, sku, ErrNotStocked)
	}
	return s.Price, nil
}

// ===== One result per supplier =====

type Result struct {
	Supplier string
	Price    int
	Err      error
	Took     time.Duration
}

// safeQuote runs quote and turns a panic into an error (Lesson 24).
// It runs INSIDE the goroutine: only there can recover catch the panic.
func safeQuote(s Supplier, sku string) (res Result) {
	start := time.Now()
	res.Supplier = s.Name
	defer func() {
		if r := recover(); r != nil {
			res.Err = fmt.Errorf("%s: panic: %v", s.Name, r)
		}
		res.Took = time.Since(start).Round(10 * time.Millisecond)
	}()
	res.Price, res.Err = quote(s, sku)
	return res
}

// ===== Sequential vs concurrent =====

func quoteAllSequential(suppliers []Supplier, sku string) []Result {
	results := make([]Result, len(suppliers))
	for i, s := range suppliers {
		results[i] = safeQuote(s, sku)
	}
	return results
}

func quoteAllConcurrent(suppliers []Supplier, sku string) []Result {
	results := make([]Result, len(suppliers)) // one slot per goroutine
	var wg sync.WaitGroup
	for i, s := range suppliers {
		wg.Go(func() {
			results[i] = safeQuote(s, sku) // each goroutine writes ONLY its own index
		})
	}
	wg.Wait() // every slot is filled after this line
	return results
}

func best(results []Result) (Result, bool) {
	var found Result
	ok := false
	for _, r := range results {
		if r.Err == nil && (!ok || r.Price < found.Price) {
			found, ok = r, true
		}
	}
	return found, ok
}

func report(title string, results []Result, total time.Duration) {
	fmt.Printf("== %s: %v ==\n", title, total.Round(10*time.Millisecond))
	for _, r := range results {
		if r.Err != nil {
			fmt.Printf("  %-10s %6v  error: %v\n", r.Supplier, r.Took, r.Err)
			continue
		}
		fmt.Printf("  %-10s %6v  ৳%d\n", r.Supplier, r.Took, r.Price)
	}
	if b, ok := best(results); ok {
		fmt.Printf("  best: %s at ৳%d\n", b.Supplier, b.Price)
	}
}

func main() {
	suppliers := []Supplier{
		{Name: "TechZone", Latency: 400 * time.Millisecond, Price: 74500},
		{Name: "GadgetBD", Latency: 150 * time.Millisecond, Price: 75900},
		{Name: "CompuMart", Latency: 250 * time.Millisecond, Price: 0},
		{Name: "QuickParts", Latency: 100 * time.Millisecond, Broken: true},
		{Name: "MegaStore", Latency: 300 * time.Millisecond, Price: 73800},
	}

	start := time.Now()
	results := quoteAllSequential(suppliers, "LAP-1")
	report("sequential", results, time.Since(start))

	start = time.Now()
	results = quoteAllConcurrent(suppliers, "LAP-1")
	report("concurrent", results, time.Since(start))
}
```

### **Run the project**

```
go run .
go run -race .   # check for data races
```

Output:

```
== sequential: 1.2s ==
  TechZone    400ms  ৳74500
  GadgetBD    150ms  ৳75900
  CompuMart   250ms  error: CompuMart: LAP-1 not stocked
  QuickParts  100ms  error: QuickParts: panic: assignment to entry in nil map
  MegaStore   300ms  ৳73800
  best: MegaStore at ৳73800
== concurrent: 400ms ==
  TechZone    400ms  ৳74500
  GadgetBD    150ms  ৳75900
  CompuMart   250ms  error: CompuMart: LAP-1 not stocked
  QuickParts  100ms  error: QuickParts: panic: assignment to entry in nil map
  MegaStore   300ms  ৳73800
  best: MegaStore at ৳73800
```

And `go run -race .` reports no races.

### **What did we practice?**

- **Same results, 3× faster**: sequential takes the sum of all latencies (1.2s); concurrent takes the slowest one (TechZone, 400ms)
- **`wg.Go` + `wg.Wait`** start one goroutine per supplier and wait for exactly all of them, with no `time.Sleep` guess
- **One slot per goroutine**: `results[i] = ...` with a pre-sized slice, so there's no shared `append` and no race
- **`results` keeps the supplier order**, even though the goroutines finished in a different order: each wrote to its own index
- **Recover inside the goroutine**: `safeQuote` has its own `defer`/`recover`, so QuickParts' panic becomes an error instead of crashing the program (Section 9)
- **Normal errors still work** (Lesson 23): CompuMart's `ErrNotStocked` is just a result like any other
- **`quote` is a plain blocking function.** Concurrency was added from the outside, in `quoteAllConcurrent`, without changing it. That's the Go style: write simple sequential functions, and let the caller decide to run them concurrently

**One problem remains:** the whole check takes as long as the **slowest** supplier. If TechZone takes 30 seconds, so does your page. Lessons 30 and 31 fix that with timeouts (`select`, `context`), and Lesson 29 shows how to use the fast answers as soon as they arrive (channels).

## **11. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Starting goroutines and letting `main` return            | `wg.Wait()` before returning |
| `time.Sleep` to "wait" for goroutines                    | `sync.WaitGroup` (or channels, Lesson 29) |
| Assuming goroutines run or finish in start order         | Never rely on order; store results by index |
| Several goroutines changing one variable (`count++`)     | Protect it (Lesson 28) or give each goroutine its own slot |
| `append` or map writes from several goroutines           | Pre-sized slice with one index each; or a mutex/channel |
| Never running `-race`                                    | `go run -race .` / `go test -race ./...` on concurrent code |
| Expecting `main`'s `recover` to catch goroutine panics   | `defer`/`recover` inside each goroutine |
| Starting a goroutine per item for tiny CPU work          | Goroutines are cheap, not free; batch small work (Lesson 32's worker pools) |
| Reading old code with `i := i` and copying it            | Not needed with `go 1.22+` in `go.mod` |

## **12. Practice exercises**

### **Exercise 1 — Fix the program**

Make every name print, **without** `time.Sleep`:

```go
func main() {
	for _, name := range []string{"Rahim", "Nadia", "Karim", "Sara"} {
		go fmt.Println("hello,", name)
	}
}
```

Run it five times. Is the order the same every time?

### **Exercise 2 — Concurrent file sizes**

Write `sizes(paths []string) []int64` that gets each file's size with `os.Stat`, one goroutine per file, storing results by index (use `-1` for files that don't exist). Test it with ten files and `-race`.

### **Exercise 3 — Measure it**

Write `simulateRequest(id int)` that sleeps a random 50–150ms (`rand.IntN`). Run 100 requests sequentially, then concurrently, and print both times. Then try 10,000 concurrent requests: how long does it take, and how many goroutines does `runtime.NumGoroutine()` report at the peak?

### **Exercise 4 — Find the race**

This code has a data race. Find it with `go run -race .`, explain it, then fix it using the one-slot-per-goroutine pattern:

```go
var found []string
var wg sync.WaitGroup
for _, word := range []string{"go", "rust", "zig", "gleam", "odin"} {
	wg.Go(func() {
		if len(word) <= 3 {
			found = append(found, word)
		}
	})
}
wg.Wait()
fmt.Println(found)
```

### **Exercise 5 — CPU-bound speed-up**

Use the `work` function from Section 7. Run 1, 2, 4, 8, 16 and 32 jobs concurrently and print the time for each. Where does the speed-up stop growing, and how does that relate to `runtime.NumCPU()`?

### **Exercise 6 — Safe `Go`**

Write `safeGo(wg *sync.WaitGroup, name string, f func())` that starts `f` with `wg.Go` and recovers from any panic inside it, printing `"task <name> panicked: ..."`. Start three tasks, one of which panics, and check that the other two finish and the program exits normally.

### **Bonus — Extend the price checker**

1. Check **three products** across the five suppliers at once (15 goroutines). Store results in a `[][]Result` (one row per product), pre-sized so each goroutine has its own cell
2. Print the best supplier per product, and the total time
3. Add a supplier with `Latency: 3 * time.Second`. Notice that **everything** now takes 3 seconds. Write down how you'd want this to behave; Lesson 30 will give you the tools

## **Phase 4 progress**

**Concurrency**

# **1/7**

- 27\. Goroutines ✅
- 28\. Synchronization: `WaitGroup`, `Mutex`, `RWMutex`, `Once`, `atomic`, `-race`
- 29\. Channels
- 30\. `select`
- 31\. `context`
- 32\. Concurrency Patterns
- 33\. Concurrency Bugs + Phase 4 capstone

Next lesson — **Lesson 28: Synchronization**: fixing the `count++` race three ways (`sync.Mutex`, `sync/atomic`, and redesign), `RWMutex` for read-heavy data, `sync.Once` for one-time setup, `WaitGroup` in depth (`Add`/`Done` vs `Go`), and making the closure-based counters from Lesson 17 safe for concurrent use.
