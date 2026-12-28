# **Phase 4 — Concurrency**

## **Lesson 32: Concurrency Patterns**

Phase 4

Lesson 32 of 33 (Phase 4: 6 of 7)

Advanced

You now have all the parts: goroutines, WaitGroups, channels, `select` and `context`. This lesson is about **combining** them. Most concurrent Go programs use one of a few standard shapes, and once you know them you rarely have to invent anything.

So far, every project started one goroutine per supplier. That's fine for 6 suppliers. With 50,000 products, it would open 50,000 connections at once, and the other server would block you or fall over. Most of these patterns answer one question: **how do I do many things at once, but not too many?**

Node.js comparison:

| Node.js                                    | Go                                             |
| ------------------------------------------ | ---------------------------------------------- |
| `Promise.all(items.map(fn))`               | One goroutine per item + WaitGroup, or `errgroup` |
| `p-limit(5)`                               | A semaphore, or `g.SetLimit(5)`                |
| A BullMQ worker with `concurrency: 5`      | A worker pool with 5 workers (in memory only)  |
| `stream.pipeline(a, b, c)`                 | Pipeline stages connected by channels          |
| `Promise.all` rejects on the first error, the rest keep running | `errgroup.WithContext` returns the first error **and cancels the rest** |

### **What you'll learn**

- Worker pools: a fixed number of goroutines sharing a queue
- Semaphores: limiting how many run at once
- Keeping results in order
- Pipelines: stages connected by channels
- Fan-out and fan-in
- `errgroup`: WaitGroup + errors + cancellation
- How to choose between them
- **Project:** a product import pipeline with workers, batches and proper error handling

The short examples in Sections 1–3 and 6 use this pretend job:

```go
func resize(id int) string {
	time.Sleep(50 * time.Millisecond)
	return fmt.Sprintf("image-%d.webp", id)
}
```

## **1. Worker pool**

A fixed number of goroutines (**workers**) take jobs from one shared channel:

```
            ┌─► worker 1 ─┐
producer ──►├─► worker 2 ─┼──► results ──► main
   (jobs)   └─► worker 3 ─┘
```

```go
jobs := make(chan int)
results := make(chan string)

var wg sync.WaitGroup
for range 3 { // 3 workers
	wg.Go(func() {
		for id := range jobs { // ends when jobs is closed
			results <- resize(id)
		}
	})
}
go func() { // the producer
	defer close(jobs)
	for id := range 9 {
		jobs <- id
	}
}()
go func() { // the closer
	wg.Wait()
	close(results)
}()

start := time.Now()
count := 0
for range results {
	count++
}
fmt.Println(count, "images in", time.Since(start).Round(10*time.Millisecond))
```

```
9 images in 150ms
```

One at a time would take 450ms. Three workers each do three jobs: 150ms.

**The shutdown runs from left to right**, and this is the part to learn by heart:

1. The producer has no more jobs → it closes `jobs`
2. Each worker's `range jobs` ends → the workers return
3. `wg.Wait()` returns → the closer closes `results`
4. `main`'s `range results` ends

Each channel is closed by its **sending** side, once all its senders have finished (Lesson 29's ownership rule).

**How many workers?** For CPU-heavy work, about `runtime.GOMAXPROCS(0)`: more can't run at the same time anyway. For I/O, whatever the **other side** can handle: the database's connection limit, or the API's rate limit. Start small and measure.

## **2. Semaphore**

A semaphore limits **how many run at once** without a queue or permanent workers. A buffered channel does the job: each value in it is a taken slot.

```go
sem := make(chan struct{}, 3) // 3 slots
var wg sync.WaitGroup

start := time.Now()
for id := range 9 {
	sem <- struct{}{} // take a slot; waits while all 3 are taken
	wg.Go(func() {
		defer func() { <-sem }() // give the slot back
		resize(id)
	})
}
wg.Wait()
fmt.Println("9 images in", time.Since(start).Round(10*time.Millisecond))
```

```
9 images in 150ms
```

- **Take the slot before starting the goroutine**, so that you never have thousands of goroutines waiting for a slot
- **Give it back with `defer`**, so that an early `return` can't lose a slot. If slots are lost, the program eventually stops

Worker pool or semaphore? If you already have a list, a semaphore is shorter. If jobs keep arriving on a channel, or each worker holds something expensive (a connection, a big buffer), use a pool.

## **3. Keeping results in order**

Results from a channel arrive in the order they **finish**. When you need the **input** order, skip the results channel and give each goroutine its own slot in a slice:

```go
ids := []int{10, 11, 12, 13}
names := make([]string, len(ids)) // one slot per input
var wg sync.WaitGroup
for i, id := range ids {
	wg.Go(func() {
		names[i] = resize(id) // each goroutine writes only its own slot
	})
}
wg.Wait()
fmt.Println(names)
```

```
[image-10.webp image-11.webp image-12.webp image-13.webp]
```

This needs no mutex: different slice elements are different memory, and `main` reads only after `Wait`. Two things would break it: using `append` (it changes the shared slice header), or using a **map** (writing to a map from several goroutines is always a race, even with different keys).

## **4. Pipeline**

A pipeline is a chain of **stages**. Each stage is a function that takes a receive channel, starts a goroutine, and returns a new receive channel:

```go
func generate(ctx context.Context, n int) <-chan int {
	out := make(chan int)
	go func() {
		defer close(out)
		for i := 1; i <= n; i++ {
			select {
			case out <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func square(ctx context.Context, in <-chan int) <-chan int {
	out := make(chan int)
	go func() {
		defer close(out)
		for v := range in {
			select {
			case out <- v * v:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}
```

Every stage follows the same three rules:

1. It **owns** its output channel and closes it with `defer close(out)`
2. It ends when its **input** is closed (`range in`)
3. Every send is **"send, or give up"** (Lesson 30), using `ctx.Done()`

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()

sum := 0
for v := range square(ctx, generate(ctx, 5)) {
	sum += v
}
fmt.Println("sum of squares:", sum)
```

```
sum of squares: 55
```

Rule 3 matters when the reader stops early. Here a million numbers could be generated, but we only want one:

```go
before := runtime.NumGoroutine()
for v := range square(ctx, generate(ctx, 1_000_000)) {
	if v > 50 {
		fmt.Println("first square over 50:", v)
		break
	}
}
cancel() // releases both stages
time.Sleep(20 * time.Millisecond)
fmt.Println("goroutines left:", runtime.NumGoroutine()-before)
```

```
first square over 50: 64
goroutines left: 0
```

**Why use a pipeline?** Items flow through one at a time, so a 10GB file needs little memory. And because the channels are unbuffered, a slow stage automatically slows down the ones before it (**back-pressure**).

**When not to:** squaring numbers this way is far **slower** than a plain loop, because each channel send costs more than the multiplication. Use a stage for work that waits (network, disk, database) or takes real CPU time.

## **5. Fan-out and fan-in**

If one stage is slow, run **several copies** of it.

- **Fan-out:** several goroutines read from the same channel. Each value goes to exactly one of them
- **Fan-in:** merge their outputs back into one channel

`merge` is the reusable part:

```go
func merge[T any](ctx context.Context, inputs ...<-chan T) <-chan T {
	out := make(chan T)
	var wg sync.WaitGroup
	for _, in := range inputs {
		wg.Go(func() {
			for v := range in {
				select {
				case out <- v:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}
```

`slowSquare` is `square` with a `time.Sleep(50 * time.Millisecond)` as the first line inside its loop:

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()

start := time.Now()
numbers := generate(ctx, 8)
var stages []<-chan int
for range 4 { // fan-out: 4 stages read the SAME channel
	stages = append(stages, slowSquare(ctx, numbers))
}
sum := 0
for v := range merge(ctx, stages...) { // fan-in
	sum += v
}
fmt.Println("sum:", sum, "in", time.Since(start).Round(10*time.Millisecond))
```

```
sum: 204 in 100ms
```

Eight values at 50ms each take 400ms with one copy, and 100ms with four. The values arrive in **no fixed order**, which doesn't matter for a sum.

You've already met both halves: a worker pool **is** fan-out, and its shared `results` channel is a simpler fan-in. Use `merge` when each source already has its **own** channel.

## **6. `errgroup`: WaitGroup + errors + cancellation**

A WaitGroup can't return errors. Writing that yourself takes an error channel or a mutex, plus a context to stop the others. The `errgroup` package does it all. It's maintained by the Go team but isn't in the standard library, so add it to the lesson's module:

```
go get golang.org/x/sync@v0.20.0
```

(This version works with Go 1.25. Newer ones, such as v0.25.0, need Go 1.26 and will raise the `go` line in your `go.mod`.)

```go
import "golang.org/x/sync/errgroup"

var ErrPayment = errors.New("payment service is down")

func call(ctx context.Context, name string, d time.Duration, fail error) error {
	select {
	case <-time.After(d):
		if fail != nil {
			return fmt.Errorf("%s: %w", name, fail)
		}
		fmt.Println(name, "ok")
		return nil
	case <-ctx.Done():
		fmt.Println(name, "cancelled")
		return ctx.Err()
	}
}

g, ctx := errgroup.WithContext(context.Background())
g.Go(func() error { return call(ctx, "stock", 20*time.Millisecond, nil) })
g.Go(func() error { return call(ctx, "payment", 50*time.Millisecond, ErrPayment) })
g.Go(func() error { return call(ctx, "shipping", 2*time.Second, nil) })

start := time.Now()
err := g.Wait()
fmt.Println("error:", err)
fmt.Println("took:", time.Since(start).Round(10*time.Millisecond))
```

```
stock ok
shipping cancelled
error: payment: payment service is down
took: 50ms
```

- `g.Go` takes a `func() error`
- The **first** error cancels `ctx`, so the others can stop
- `g.Wait()` waits for **all** of them, then returns that first error. The later `context canceled` from shipping is ignored

It only works if the functions **use the `ctx` that `WithContext` returned**. Pass them another one, and shipping would run its full 2 seconds.

### **`SetLimit`: a built-in semaphore**

```go
ids := []int{1, 2, 3, 4, 5, 6}
names := make([]string, len(ids))

var g errgroup.Group // no context needed here
g.SetLimit(2)        // before the first g.Go
start := time.Now()
for i, id := range ids {
	g.Go(func() error { // waits while 2 are running
		names[i] = resize(id)
		return nil
	})
}
if err := g.Wait(); err != nil {
	fmt.Println(err)
	return
}
fmt.Println(len(names), "images in", time.Since(start).Round(10*time.Millisecond))
```

```
6 images in 150ms
```

Limited concurrency, results in order, and error handling, in about ten lines. **For "do this for every item in a list", make this your default.**

### **Stop at the first error, or collect them all?**

`errgroup` fits when one failure makes the rest pointless: if payment is down, there's no order. When failures are **independent** (one bad row out of 1,000), don't return them from `g.Go`. Store each error with its result and keep going. The project does both.

## **7. Which one should I use?**

| Situation                                              | Use |
| ------------------------------------------------------ | --- |
| A few different calls; one failure fails everything    | `errgroup.WithContext` |
| The same work for each item in a list                  | `errgroup` + `SetLimit`, writing to a slice by index |
| Jobs that keep arriving, or workers with their own connection | Worker pool |
| Several steps with different speeds, or data too big for memory | Pipeline |
| One slow step in a pipeline                            | Fan-out for that step |
| Several channels to read as one                        | Fan-in (`merge`) |
| Limiting something used from many places in the program | One shared semaphore |
| Work that's already fast enough                        | **A plain loop** |

## **8. Practical project — Product import pipeline**

A shop uploads a file of products. For each line we parse it, ask the warehouse API for the stock (slow: 100ms), and save the products to the database in batches of 4.

```
readRows ──rows──► processRows × N ──results──► saveResults
 1 goroutine        N goroutines                 1 goroutine
```

There are **two kinds of error**, handled differently:

- **A bad row** (wrong price, unknown SKU) is recorded with its line number, and the import continues
- **A fatal error** (the database disk is full) stops the whole pipeline at once

Run `go get golang.org/x/sync@v0.20.0` first if you skipped Section 6.

```go
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const input = `LAP-1,Laptop,74500
MOU-1,Mouse,850
KEY-1,Keyboard,abc
MON-1,Monitor,18500
CAM-1,Webcam,3200
XXX-9,Mystery box,100
HDD-1,Hard disk,5600
SSD-1,SSD,7900
RAM-1
RAM-2,Memory,4100
USB-1,USB hub,1200
SPK-1,Speaker,2600`

type Row struct {
	Line int
	Text string
}

type Product struct {
	SKU   string
	Name  string
	Price int
	Stock int
}

// Result is one processed row: a product, or the reason it was rejected.
type Result struct {
	Line    int
	Product Product
	Err     error
}

var (
	ErrUnknownSKU = errors.New("unknown SKU")
	ErrDiskFull   = errors.New("disk full")
)

func parse(text string) (Product, error) {
	fields := strings.Split(text, ",")
	if len(fields) != 3 {
		return Product{}, fmt.Errorf("want 3 fields, got %d", len(fields))
	}
	price, err := strconv.Atoi(fields[2])
	if err != nil {
		return Product{}, fmt.Errorf("bad price %q", fields[2])
	}
	return Product{SKU: fields[0], Name: fields[1], Price: price}, nil
}

// lookupStock pretends to call the warehouse API: 100ms per product.
func lookupStock(ctx context.Context, sku string) (int, error) {
	select {
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if sku == "XXX-9" {
		return 0, fmt.Errorf("%w %s", ErrUnknownSKU, sku)
	}
	return 10, nil
}

// Store pretends to be a database. It fails once it holds max products.
type Store struct {
	products []Product
	max      int
}

func (s *Store) SaveBatch(ctx context.Context, batch []Product) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(s.products)+len(batch) > s.max {
		return ErrDiskFull
	}
	s.products = append(s.products, batch...)
	return nil
}

// send delivers v, or gives up when ctx is cancelled.
func send[T any](ctx context.Context, out chan<- T, v T) error {
	select {
	case out <- v:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stage 1: one goroutine reads the lines.
func readRows(ctx context.Context, r io.Reader, out chan<- Row) error {
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		if err := send(ctx, out, Row{line, scanner.Text()}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// Stage 2: several goroutines run this. A bad row becomes a Result with Err
// and the import goes on; only cancellation stops the worker.
func processRows(ctx context.Context, in <-chan Row, out chan<- Result) error {
	for row := range in {
		p, err := parse(row.Text)
		if err == nil {
			p.Stock, err = lookupStock(ctx, p.SKU)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := send(ctx, out, Result{row.Line, p, err}); err != nil {
			return err
		}
	}
	return nil
}

type Summary struct {
	Saved    int
	Rejected []Result
}

// Stage 3: one goroutine saves in batches. It alone touches summary and
// store, so neither needs a mutex.
func saveResults(ctx context.Context, in <-chan Result, store *Store, batchSize int, summary *Summary) error {
	var batch []Product
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := store.SaveBatch(ctx, batch); err != nil {
			return fmt.Errorf("save batch: %w", err)
		}
		summary.Saved += len(batch)
		batch = batch[:0]
		return nil
	}

	for r := range in {
		if r.Err != nil {
			summary.Rejected = append(summary.Rejected, r)
			continue
		}
		batch = append(batch, r.Product)
		if len(batch) == batchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush() // the last, partly filled batch
}

// Import runs the pipeline. The first fatal error cancels every stage.
func Import(ctx context.Context, r io.Reader, store *Store, workers int) (Summary, error) {
	g, ctx := errgroup.WithContext(ctx)
	rows := make(chan Row)
	results := make(chan Result)
	var summary Summary

	g.Go(func() error {
		defer close(rows)
		return readRows(ctx, r, rows)
	})

	var wg sync.WaitGroup // knows when all the WORKERS are finished
	wg.Add(workers)
	for range workers {
		g.Go(func() error {
			defer wg.Done()
			return processRows(ctx, rows, results)
		})
	}
	g.Go(func() error {
		wg.Wait()
		close(results)
		return nil
	})

	g.Go(func() error {
		return saveResults(ctx, results, store, 4, &summary)
	})

	err := g.Wait() // every goroutine has returned, so summary is safe to read
	slices.SortFunc(summary.Rejected, func(a, b Result) int { return a.Line - b.Line })
	return summary, err
}

func main() {
	run := func(title string, workers, maxProducts int) {
		before := runtime.NumGoroutine()
		start := time.Now()
		summary, err := Import(context.Background(), strings.NewReader(input), &Store{max: maxProducts}, workers)
		took := time.Since(start).Round(50 * time.Millisecond)

		fmt.Printf("== %s\nsaved %d in %v, error: %v\n", title, summary.Saved, took, err)
		if err == nil {
			for _, r := range summary.Rejected {
				fmt.Printf("  line %d rejected: %v\n", r.Line, r.Err)
			}
		}
		fmt.Printf("goroutines still running: %d\n\n", runtime.NumGoroutine()-before)
	}

	run("1 worker", 1, 100)
	run("5 workers", 5, 100)
	run("5 workers, disk full after 6 products", 5, 6)
}
```

### **Run the project**

```
go run .
go run -race .
```

Output:

```
== 1 worker
saved 9 in 1s, error: <nil>
  line 3 rejected: bad price "abc"
  line 6 rejected: unknown SKU XXX-9
  line 9 rejected: want 3 fields, got 1
goroutines still running: 0

== 5 workers
saved 9 in 200ms, error: <nil>
  line 3 rejected: bad price "abc"
  line 6 rejected: unknown SKU XXX-9
  line 9 rejected: want 3 fields, got 1
goroutines still running: 0

== 5 workers, disk full after 6 products
saved 4 in 200ms, error: save batch: disk full
goroutines still running: 0
```

`go run -race .` reports no races.

### **What did we practice?**

- **Only the slow stage is fanned out.** There are 10 lookups of 100ms (two rows fail in `parse`, before the lookup). One worker needs 1s, five need 200ms. Reading and saving stay at one goroutine each
- **Two tools with two jobs:** the `errgroup` watches **all** goroutines for errors, and the WaitGroup only knows when the **workers** are finished, so `results` can be closed. `g.Wait()` can't do that: it also waits for `saveResults`, which is itself waiting for `results` to close. That would be a deadlock
- **`wg.Add(workers)` with `defer wg.Done()`** instead of `wg.Go`, because here `g.Go` starts the goroutine
- **No mutex anywhere.** One goroutine owns `summary` and `store`. `Import` reads `summary` only after `g.Wait()`
- **Bad rows travel as data** (`Result.Err`), while fatal errors are **returned** from `g.Go`
- **Cancellation is checked before a row is rejected.** Otherwise a lookup interrupted by a full disk would be reported as a bad row
- **When the disk is full**, the first batch of 4 is saved, the second fails, and every stage stops. `saved 4` is honest: the caller knows what did get in. Phase 6 shows how a database transaction can undo it
- **`batch[:0]` reuses the slice's memory.** That's safe because `SaveBatch` copies the products. If it kept the slice itself, the next batch would overwrite the saved one (Lesson 18's aliasing bug)

## **9. Common mistakes**

| Mistake                                                | Fix |
| ------------------------------------------------------ | --- |
| One goroutine per item for thousands of network calls  | `SetLimit`, a semaphore or a pool |
| Never closing `jobs`                                   | Workers wait forever. The producer does `defer close(jobs)` |
| A worker closes `results`                              | The other workers panic when they send. Close it once, after `wg.Wait()` |
| `wg.Wait()` in `main` **before** reading `results`     | Deadlock: workers can't send. Wait in a separate goroutine |
| Plain `out <- v` in a stage                            | `select` with `ctx.Done()`, or it leaks when the reader stops |
| `append` to a shared slice from several goroutines     | Write by index, or use one collecting goroutine |
| Not using the `ctx` from `errgroup.WithContext`        | Cancellation never reaches the work |
| Using that `ctx` **after** `g.Wait()`                  | It's always cancelled by then. Use the parent context |
| Expecting `errgroup` to return every error             | Only the first. Store the others with their results |
| Forgetting to give a semaphore slot back               | `defer func() { <-sem }()` |
| A pipeline for tiny, fast steps                        | A plain loop is faster and simpler |

## **10. Practice exercises**

### **Exercise 1 — Measure the pool**

Run Section 1's pool for 40 jobs with 1, 2, 4, 8, 40 and 100 workers, and print a table of the times. When does adding workers stop helping, and why?

### **Exercise 2 — Generic `mapLimit`**

Write a function that runs `fn` for every item, at most `limit` at a time, returns the results **in input order**, and stops at the first error:

```go
func mapLimit[T, R any](ctx context.Context, items []T, limit int, fn func(context.Context, T) (R, error)) ([]R, error)
```

Test it with 10 items where number 7 fails. How many calls were made?

### **Exercise 3 — Text pipeline**

Build a pipeline of three stages: `lines` → `words` (splits each line) → `longWords` (keeps words with 6 or more letters). Print the first 5 long words of a text, then stop, and prove that nothing leaks.

### **Exercise 4 — Order page**

A page needs the user (80ms), their orders (120ms) and recommendations (300ms). Load all three at once with `errgroup`. If the user or the orders fail, the page fails. If the recommendations fail or take longer than 150ms, show the page **without** them.

### **Exercise 5 — Ordered pipeline**

In the project, products are saved in the order they finish. Change it so they are saved in **line order**, still with 5 workers. (Hint: `Result` has a `Line`. Keep early results in a map until the next expected line arrives.)

### **Exercise 6 — Find the bugs**

This pool has three bugs. Find and fix them:

```go
func process(ids []int) []string {
	jobs := make(chan int)
	results := make(chan string)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for id := range jobs {
				results <- resize(id)
			}
			close(results)
		})
	}
	for _, id := range ids {
		jobs <- id
	}
	wg.Wait()

	var names []string
	for name := range results {
		names = append(names, name)
	}
	return names
}
```

### **Bonus — Extend the import**

1. Read a real CSV file with `encoding/csv` and take `-workers` and `-batch` flags (Lesson 19)
2. Retry a failed stock lookup up to 3 times (Lesson 31, Exercise 3), but don't retry `ErrUnknownSKU`
3. Stop the import with a clear error if more than 5 rows are rejected
4. Handle Ctrl+C: stop, then print how many products were saved

## **Phase 4 progress**

**Concurrency**

# **6/7**

- 27\. Goroutines ✅
- 28\. Synchronization ✅
- 29\. Channels ✅
- 30\. `select` ✅
- 31\. `context` ✅
- 32\. Concurrency Patterns ✅
- 33\. Concurrency Bugs + Phase 4 capstone

Next lesson — **Lesson 33: Concurrency Bugs**: deadlocks, goroutine leaks and data races, how each one looks when it happens, and the tools that find them. Then the **Phase 4 capstone**: a concurrent URL health checker with a worker pool, timeouts and a results summary.
