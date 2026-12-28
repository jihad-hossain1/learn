# **Phase 4 — Concurrency**

## **Lesson 31: `context`**

Phase 4

Lesson 31 of 33 (Phase 4: 5 of 7)

Intermediate → Advanced

Lesson 30 ended with a problem. The price checker gave up after 500ms, but SlowCorp's `quote()` kept working for another 1.5 seconds, because nothing told it to stop. The `done` channel only stopped goroutines from waiting to **send**. It didn't stop the **work**.

To stop the work, the signal has to reach every function in the call chain, including the HTTP client and the database driver. For that, everyone must agree on **one standard signal**. In Go that's `context.Context`: a value you pass down through function calls that says *"stop when this is cancelled, or when this deadline passes"*.

Node.js comparison:

| Node.js                                       | Go                                                  |
| --------------------------------------------- | --------------------------------------------------- |
| `const ac = new AbortController()`            | `ctx, cancel := context.WithCancel(parent)`         |
| `ac.abort()`                                  | `cancel()`                                          |
| `ac.abort(reason)` / `signal.reason`          | `WithCancelCause` / `context.Cause(ctx)`            |
| `AbortSignal.timeout(500)`                    | `context.WithTimeout(parent, 500*time.Millisecond)` |
| `signal.aborted`                              | `ctx.Err() != nil`                                  |
| `signal.addEventListener("abort", ...)`       | `<-ctx.Done()` in a `select`                        |
| `fetch(url, { signal })`                      | `http.NewRequestWithContext(ctx, ...)`              |
| `AsyncLocalStorage` (request ID, user)        | `context.WithValue`, passed explicitly              |

The big difference: in Node, passing a `signal` is optional and often forgotten. In Go, `ctx` is the **first parameter** of almost every function that does I/O.

### **What you'll learn**

- `context.Background`, `WithCancel`, `ctx.Done()` and `ctx.Err()`
- `WithTimeout` and `WithDeadline`, and why you always `defer cancel()`
- Passing `ctx` through a call chain, and checking errors at the top
- The context tree: how cancellation spreads
- Making your own functions cancellable, including CPU-heavy loops
- Cancelling a real HTTP request
- Recording **why** something was cancelled
- Context values, and why to use them sparingly
- **Project:** the price checker finally cancels the work itself

## **1. What a context is**

`context.Context` is a small interface:

```go
type Context interface {
	Done() <-chan struct{}             // closed when the context is cancelled
	Err() error                        // nil, or why it was cancelled
	Deadline() (time.Time, bool)       // when it will expire, if it has a deadline
	Value(key any) any                 // request-scoped data (Section 9)
}
```

`Done()` is exactly Lesson 30's `done` channel: closing it wakes every goroutine that's waiting on it.

You never implement this interface yourself. You start from a **root** and **derive** new contexts from it:

```go
context.Background() // the root: never cancelled. Use it in main, at startup and in scripts
context.TODO()       // the same, but means "I haven't decided which context belongs here yet"
```

## **2. `WithCancel`: stop on demand**

`context.WithCancel(parent)` returns a new context and a `cancel` function that cancels it:

```go
func worker(ctx context.Context, id int) {
	for step := 1; ; step++ {
		select {
		case <-ctx.Done():
			fmt.Printf("worker %d: stopping at step %d: %v\n", id, step, ctx.Err())
			return
		case <-time.After(20 * time.Millisecond): // one step of work
		}
	}
}

ctx, cancel := context.WithCancel(context.Background())
defer cancel()

finished := make(chan struct{})
go func() { worker(ctx, 1); close(finished) }()

fmt.Println("before:", ctx.Err())
time.Sleep(110 * time.Millisecond)
cancel()
<-finished
fmt.Println("after:", ctx.Err())
```

```
before: <nil>
worker 1: stopping at step 6: context canceled
after: context canceled
```

(The step number depends on timing.)

- **`cancel()` only sends a signal.** It doesn't kill the goroutine and doesn't wait for it. The goroutine must check `ctx.Done()` and return. That's why `finished` is still needed
- **`cancel()` can be called many times**, from any goroutine. Closing a `done` channel twice panics; calling `cancel` twice is safe

## **3. `WithTimeout` and `WithDeadline`: stop by the clock**

`time.Sleep` can't be interrupted. This version can, and you'll use it in the rest of the lesson:

```go
// sleep is time.Sleep that can be cancelled.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
```

This is **the** pattern for a cancellable function: a `select` between the work and `ctx.Done()`, returning `ctx.Err()`.

`WithTimeout` cancels automatically after a duration:

```go
ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
defer cancel()

fmt.Println("short:", sleep(ctx, 30*time.Millisecond))
fmt.Println("long: ", sleep(ctx, 5*time.Second))

if deadline, ok := ctx.Deadline(); ok {
	fmt.Println("deadline passed:", time.Now().After(deadline))
}
```

```
short: <nil>
long:  context deadline exceeded
deadline passed: true
```

The 5-second sleep returned after about 70ms, because the 100ms belongs to the **context**, not to each call. The first sleep had already used 30ms of it.

`context.WithDeadline(parent, t)` is the same with a fixed **moment** instead of a duration. `WithTimeout(parent, d)` is short for `WithDeadline(parent, time.Now().Add(d))`.

### **Always `defer cancel()`**

Even with a timeout, call `cancel` when you're finished. Otherwise the context's timer and its link to the parent stay in memory until the timeout fires. For `WithCancel` on a long-lived parent, that could be until the program ends.

`go vet` catches it if you throw `cancel` away:

```go
ctx, _ := context.WithTimeout(context.Background(), time.Second)
```

```
the cancel function returned by context.WithTimeout should be called, not discarded, to avoid a context leak
```

## **4. Passing `ctx` through the call chain**

Each function takes `ctx` and passes it on. Only the **bottom** function, which does the waiting, needs a `select`:

```go
func handler(ctx context.Context) error {
	if err := service(ctx); err != nil {
		return fmt.Errorf("handler: %w", err)
	}
	return nil
}

func service(ctx context.Context) error {
	if err := query(ctx); err != nil {
		return fmt.Errorf("service: %w", err)
	}
	return nil
}

func query(ctx context.Context) error { return sleep(ctx, time.Second) } // a slow database

ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
defer cancel()

err := handler(ctx)
fmt.Println(err)
switch {
case errors.Is(err, context.DeadlineExceeded):
	fmt.Println("→ too slow")
case errors.Is(err, context.Canceled):
	fmt.Println("→ caller gave up")
}
```

```
handler: service: context deadline exceeded
→ too slow
```

The two errors mean different things:

| Error                      | Meaning                            | Typical reaction                   |
| -------------------------- | ---------------------------------- | ---------------------------------- |
| `context.DeadlineExceeded` | It took too long                   | Log it, return a timeout, maybe retry |
| `context.Canceled`         | Someone called `cancel()`          | Usually nothing: the result isn't wanted |

Use `errors.Is`, not `==`, because the error is usually wrapped with `%w` on the way up (Lesson 23).

### **The rules**

1. `ctx` is the **first parameter**, named `ctx`: `func GetProduct(ctx context.Context, id string) (Product, error)`
2. **Pass it on.** Calling `context.Background()` in the middle of a chain disconnects everything below it from cancellation
3. **Don't store it in a struct.** A context belongs to one operation, while a struct usually lives longer
4. **Never pass `nil`.** Use `context.TODO()` if you don't have one yet

## **5. The context tree**

Every derived context is a **child** of its parent. Cancellation flows **down**, never up or sideways:

```go
parent, cancelParent := context.WithCancel(context.Background())
defer cancelParent()
childA, cancelA := context.WithCancel(parent)
defer cancelA()
childB, cancelB := context.WithTimeout(parent, time.Hour)
defer cancelB()

cancelA()
fmt.Println("A:", childA.Err(), "| B:", childB.Err(), "| parent:", parent.Err())
cancelParent()
fmt.Println("A:", childA.Err(), "| B:", childB.Err(), "| parent:", parent.Err())
```

```
A: context canceled | B: <nil> | parent: <nil>
A: context canceled | B: context canceled | parent: context canceled
```

A web server uses this naturally: each request has its own context, and each query made for that request is a child. If the browser disconnects, all of that request's queries stop, while other requests carry on.

**A child can't outlive its parent.** It can shorten the deadline, but never extend it:

```go
short, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
defer cancelShort()
long, cancelLong := context.WithTimeout(short, time.Hour)
defer cancelLong()

start := time.Now()
<-long.Done()
fmt.Println("the \"1 hour\" child ended after", time.Since(start).Round(10*time.Millisecond))
```

```
the "1 hour" child ended after 50ms
```

## **6. Cancelling CPU-heavy work**

A calculation has no channel to wait on, so there's nothing to `select`. Check `ctx.Err()` now and then instead:

```go
func sum(ctx context.Context, n int) (int, error) {
	total := 0
	for i := range n {
		if i%1_000_000 == 0 { // check now and then, not on every step
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		total += i % 7
	}
	return total, nil
}

ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
defer cancel()
_, err := sum(ctx, 100_000_000_000)
fmt.Println("sum:", err)
```

```
sum: context deadline exceeded
```

If each step is slow (processing a file, resizing an image), check on **every** step. If steps take nanoseconds, check every so many, so that the check doesn't slow the loop down.

## **7. Real I/O: cancelling an HTTP request**

You rarely write the `select` yourself, because the standard library already supports contexts. Use the functions that accept one:

| Without context        | With context                                     |
| ---------------------- | ------------------------------------------------ |
| `http.NewRequest(...)` | `http.NewRequestWithContext(ctx, ...)`           |
| `db.Query(...)`        | `db.QueryContext(ctx, ...)` (Phase 6)            |
| `exec.Command(...)`    | `exec.CommandContext(ctx, ...)` kills the process |

```go
func fetch(url string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body) // reading the body is covered by the timeout too
	return string(body), err
}
```

Try it against a test server that takes 2 seconds (`net/http/httptest` starts a real server on your machine):

```go
server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	select {
	case <-time.After(2 * time.Second):
		fmt.Fprint(w, "slow answer")
	case <-r.Context().Done(): // the client disconnected
	}
}))
defer server.Close()

start := time.Now()
_, err := fetch(server.URL, 100*time.Millisecond)
fmt.Println("deadline exceeded:", errors.Is(err, context.DeadlineExceeded))
fmt.Println("took:", time.Since(start).Round(50*time.Millisecond))
```

```
deadline exceeded: true
took: 100ms
```

Look at the server side too: `r.Context()` is cancelled when the client disconnects. So the timeout stopped the work at **both** ends. HTTP gets a whole phase of its own (Phase 5).

`fetch` creates its own root context to keep the example short. In a real program it would take `ctx` as its first parameter (rule 2 above).

## **8. Why was it cancelled? `WithCancelCause`**

`ctx.Err()` only ever says "canceled" or "deadline exceeded". To record the real reason, use `WithCancelCause`, whose `cancel` takes an error:

```go
var ErrOutOfStock = errors.New("product went out of stock")

ctx, cancel := context.WithCancelCause(context.Background())
defer cancel(nil)

cancel(ErrOutOfStock)
cancel(errors.New("too late")) // ignored: the first cancel wins

fmt.Println("Err:  ", ctx.Err())
fmt.Println("Cause:", context.Cause(ctx))
```

```
Err:   context canceled
Cause: product went out of stock
```

`context.Cause` works on any context. If no cause was given, it returns the same as `ctx.Err()`.

## **9. Context values (sparingly)**

A context can also carry data. The right use is information **about the request** that many layers need, but that doesn't change what they do: a request ID for logs, a trace ID, the logged-in user.

```go
type requestIDKey struct{} // private type: no other package can clash with this key

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func RequestID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(requestIDKey{}).(string)
	return id, ok
}

func logf(ctx context.Context, format string, args ...any) {
	id, ok := RequestID(ctx)
	if !ok {
		id = "-"
	}
	fmt.Printf("[%s] %s\n", id, fmt.Sprintf(format, args...))
}

ctx := WithRequestID(context.Background(), "req-42")
logf(ctx, "checking %s", "LAP-1")
logf(context.Background(), "no request here")
```

```
[req-42] checking LAP-1
[-] no request here
```

- **Use a private key type**, never a plain string like `"id"`, which another package could also use
- **Hide it behind two small functions**, so the type assertion lives in one place

**Why sparingly?** `Value` returns `any`: the compiler can't tell you a value is missing, and the function signature doesn't show it's needed. **If a function needs something to do its job, make it a parameter.** A database connection, a product ID or a config setting never belongs in a context.

### **Keep the values, drop the cancellation**

Sometimes work must finish even though the request is over, such as writing an audit log. `context.WithoutCancel` keeps the values but ignores the parent's cancellation:

```go
ctx, cancel := context.WithCancel(WithRequestID(context.Background(), "req-42"))
cancel()

audit := context.WithoutCancel(ctx)
id, _ := RequestID(audit)
fmt.Println(ctx.Err(), "|", audit.Err(), "|", id)
```

```
context canceled | <nil> | req-42
```

It has no deadline either, so usually wrap it in a new `WithTimeout`.

## **10. Practical project — A price check that really stops**

The price checker from Lesson 30, with `context` replacing the `done` channel:

- **`quote()` itself is cancellable**, so SlowCorp stops at the deadline
- **"Good enough" rule:** stop early once a price is low enough, and record why
- **Ctrl+C** cancels everything cleanly, using `signal.NotifyContext`

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"sync"
	"time"
)

type Supplier struct {
	Name    string
	Latency time.Duration
	Price   int // 0 = doesn't stock it
}

var (
	ErrNotStocked = errors.New("not stocked")
	ErrGoodEnough = errors.New("found a good enough price")
)

// sleep is time.Sleep that can be cancelled.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// quote stops as soon as ctx is cancelled: the WORK is cancelled,
// not just the waiting for it.
func quote(ctx context.Context, s Supplier, sku string) (int, error) {
	if err := sleep(ctx, s.Latency); err != nil {
		return 0, fmt.Errorf("quote %s from %s: %w", sku, s.Name, err)
	}
	if s.Price == 0 {
		return 0, fmt.Errorf("%s %w", sku, ErrNotStocked)
	}
	return s.Price, nil
}

type Result struct {
	Supplier string
	Price    int
	Err      error
}

// quoteStream closes the returned channel when every supplier has answered,
// or soon after ctx is cancelled.
func quoteStream(ctx context.Context, suppliers []Supplier, sku string) <-chan Result {
	out := make(chan Result)
	var wg sync.WaitGroup
	for _, s := range suppliers {
		wg.Go(func() {
			price, err := quote(ctx, s, sku)
			select {
			case out <- Result{s.Name, price, err}:
			case <-ctx.Done(): // replaces Lesson 30's done channel
			}
		})
	}
	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}

type Report struct {
	Best    Result
	Missing []string // suppliers that didn't answer in time
	Reason  error    // why we stopped early; nil if everyone answered
}

// checkPrices returns the best price found before ctx ends. It stops early
// when a price is at or below goodEnough (0 = never stop early).
func checkPrices(ctx context.Context, suppliers []Supplier, sku string, goodEnough int) Report {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	start := time.Now()
	answered := map[string]bool{}
	var best Result

	for r := range quoteStream(ctx, suppliers, sku) {
		if errors.Is(r.Err, context.Canceled) || errors.Is(r.Err, context.DeadlineExceeded) {
			continue // cancelled, so not an answer
		}
		answered[r.Supplier] = true
		elapsed := time.Since(start).Round(25 * time.Millisecond).Milliseconds()
		if r.Err != nil {
			fmt.Printf("%4dms  %-10s error: %v\n", elapsed, r.Supplier, r.Err)
			continue
		}
		fmt.Printf("%4dms  %-10s ৳%d\n", elapsed, r.Supplier, r.Price)
		if best.Supplier == "" || r.Price < best.Price {
			best = r
		}
		if r.Price <= goodEnough {
			cancel(ErrGoodEnough) // stops the other suppliers; the stream then closes
		}
	}

	report := Report{Best: best}
	for _, s := range suppliers {
		if !answered[s.Name] {
			report.Missing = append(report.Missing, s.Name)
		}
	}
	slices.Sort(report.Missing)
	if len(report.Missing) > 0 {
		report.Reason = context.Cause(ctx)
	}
	return report
}

func main() {
	suppliers := []Supplier{
		{"TechZone", 400 * time.Millisecond, 74500},
		{"GadgetBD", 150 * time.Millisecond, 75900},
		{"CompuMart", 250 * time.Millisecond, 0},
		{"QuickParts", 100 * time.Millisecond, 76200},
		{"MegaStore", 300 * time.Millisecond, 73800},
		{"SlowCorp", 2 * time.Second, 71000}, // the cheapest, but very slow
	}

	// The root context: Ctrl+C cancels everything below it.
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	run := func(title string, goodEnough int) {
		fmt.Println("==", title)
		before := runtime.NumGoroutine()

		ctx, cancel := context.WithTimeout(root, 500*time.Millisecond)
		defer cancel()

		start := time.Now()
		report := checkPrices(ctx, suppliers, "LAP-1", goodEnough)
		took := time.Since(start).Round(25 * time.Millisecond)

		if report.Best.Supplier == "" {
			fmt.Println("no price found")
		} else {
			fmt.Printf("best: %s at ৳%d after %v\n", report.Best.Supplier, report.Best.Price, took)
		}
		fmt.Printf("missing: %v, reason: %v\n", report.Missing, report.Reason)

		time.Sleep(10 * time.Millisecond) // let finished goroutines exit
		fmt.Printf("goroutines still running: %d\n\n", runtime.NumGoroutine()-before)
	}

	run("Deadline of 500ms", 0)
	run("Stop at ৳76000 or less", 76000)
}
```

### **Run the project**

```
go run .
go run -race .
```

Output:

```
== Deadline of 500ms
 100ms  QuickParts ৳76200
 150ms  GadgetBD   ৳75900
 250ms  CompuMart  error: LAP-1 not stocked
 300ms  MegaStore  ৳73800
 400ms  TechZone   ৳74500
best: MegaStore at ৳73800 after 500ms
missing: [SlowCorp], reason: context deadline exceeded
goroutines still running: 0

== Stop at ৳76000 or less
 100ms  QuickParts ৳76200
 150ms  GadgetBD   ৳75900
best: GadgetBD at ৳75900 after 150ms
missing: [CompuMart MegaStore SlowCorp TechZone], reason: found a good enough price
goroutines still running: 0
```

`go run -race .` reports no races.

### **Lesson 30 vs. Lesson 31**

|                                        | Lesson 30 (`done`) | Lesson 31 (`context`) |
| -------------------------------------- | ------------------ | --------------------- |
| Still running right after the deadline | 2 goroutines       | **0**                 |
| SlowCorp's work stops after            | 2 seconds          | **500ms**             |

### **What did we practice?**

- **`quote()` accepts `ctx`**, so cancelling stops the work, not just the waiting
- **The main loop became a plain `range`.** It needs no deadline case: when `ctx` ends, every `quote()` returns, the WaitGroup finishes and the channel closes. The loop ends by itself
- **Three levels of context:** `root` (Ctrl+C) → 500ms timeout → `checkPrices`' own cancel. `checkPrices` doesn't know or care which level stopped it
- **`context.Cause(ctx)`** tells a deadline apart from "good enough"
- **Cancellation errors aren't supplier errors**, so the loop skips them. Those suppliers show up as "missing" instead

### **Try Ctrl+C**

Start the built program and press Ctrl+C within the first half second:

```
go build -o pricecheck . && ./pricecheck
```

The current check stops at once and prints the best price so far. The second check finds its context already cancelled and reports `no price found`. The reason is `interrupt signal received` on Go 1.26 or newer, and `context canceled` on Go 1.25.

After the first Ctrl+C, further ones are swallowed until `stop()` is called. A long-running program usually calls `stop()` as soon as `root` is cancelled, so that a second Ctrl+C can force it to quit. Lesson 39 uses the same function to shut a web server down gracefully.

## **11. Common mistakes**

| Mistake                                                | Fix |
| ------------------------------------------------------ | --- |
| Not calling `cancel`, or `ctx, _ := ...`               | `defer cancel()` on the next line |
| `defer cancel()` inside a loop                         | Defers run when the **function** ends. Move the loop body into its own function |
| Accepting `ctx` but never using it                     | Pass it down, `select` on `ctx.Done()`, or check `ctx.Err()` |
| `context.Background()` in the middle of a call chain   | Pass on the `ctx` you received |
| Expecting `cancel()` to kill or wait for a goroutine   | It only signals. The goroutine must check, and you wait with a WaitGroup or channel |
| `err == context.Canceled`                              | `errors.Is(err, context.Canceled)` |
| Returning `ctx`, then calling `cancel` before it's used | Whoever creates the context cancels it, **after** the work is finished |
| Storing `ctx` in a struct                              | Pass it to each method |
| Real parameters hidden in `WithValue`                  | Make them normal parameters |
| String keys in `WithValue`                             | A private `type fooKey struct{}` |

## **12. Practice exercises**

### **Exercise 1 — Cancellable countdown**

Write `countdown(ctx context.Context, from int) error` that prints one number per 100ms. Run it from 10 with a 450ms timeout, then again with a 2s timeout. Print which one finished and which one timed out, using `errors.Is`.

### **Exercise 2 — First replica wins**

Redo Lesson 30's Exercise 1 with `context`: query three replicas (120ms, 80ms, 200ms), use the first answer, and **cancel the other two**. Each replica prints "finished" or "cancelled". Prove that nothing leaks with `runtime.NumGoroutine()`.

### **Exercise 3 — Retry with a total deadline**

Write `retry(ctx context.Context, attempts int, fn func(context.Context) error) error`. It waits 50ms, 100ms, 200ms… between attempts. Those waits must be cancellable too. Test it with a function that always fails and a 300ms timeout. Return an error that contains both the last failure and the context error (hint: `errors.Join`, Lesson 23).

### **Exercise 4 — A timeout per item**

Process 5 jobs one after another, each with its **own** 100ms timeout, inside a **total** timeout of 350ms. The jobs take 50, 200, 80, 200 and 50ms. Before running it, write down which jobs you expect to succeed. Be careful where you put `defer cancel()`.

### **Exercise 5 — Request ID**

Add a request ID to the project: `main` sets it, and `quote()` logs `[req-1] asking TechZone` without a new parameter. Then explain in a comment why `sku` should **not** be passed the same way.

### **Exercise 6 — Find the bugs**

This function has three context mistakes. Find and fix them:

```go
func loadPage(ctx context.Context, urls []string) error {
	for _, u := range urls {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := load(c, u); err == context.DeadlineExceeded {
			fmt.Println("slow:", u)
		} else if err != nil {
			return err
		}
	}
	return nil
}
```

### **Bonus — Extend the price check**

1. Add a **per-supplier** timeout of 350ms inside the overall 500ms. How do you tell "this supplier was too slow" from "the whole check ran out of time"? (Hint: look at both the child's and the parent's `Err()`, or use `context.WithTimeoutCause`)
2. Make the deadline and the good-enough price command-line flags (Lesson 19)
3. Replace `quote()`'s sleep with a real HTTP call to an `httptest` server that waits `s.Latency` before answering. Check that the server sees `r.Context()` being cancelled

## **Phase 4 progress**

**Concurrency**

# **5/7**

- 27\. Goroutines ✅
- 28\. Synchronization ✅
- 29\. Channels ✅
- 30\. `select` ✅
- 31\. `context` ✅
- 32\. Concurrency Patterns
- 33\. Concurrency Bugs + Phase 4 capstone

Next lesson — **Lesson 32: Concurrency Patterns**: the standard ways to combine everything so far. Worker pools, pipelines, fan-out and fan-in, limiting concurrency with a semaphore, and `errgroup`, which combines a WaitGroup, error handling and context cancellation.
