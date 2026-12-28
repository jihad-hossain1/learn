# **Phase 4 — Concurrency**

## **Lesson 30: `select`**

Phase 4

Lesson 30 of 33 (Phase 4: 4 of 7)

Intermediate → Advanced

A channel receive waits for **one** channel. Real programs need to wait for **whichever comes first**:

- a result **or** a timeout
- the next job **or** a "stop" signal
- a message from the email service **or** the SMS service
- a value to send **or** news that nobody is listening any more

`select` does exactly that. It's the `switch` statement of channels, and with it you can finally fix the two problems left open in Lesson 29: the price checker had no **deadline**, and an early-stopping receiver left **blocked senders** behind.

Node.js comparison:

| Node.js                                                  | Go                                         |
| -------------------------------------------------------- | ------------------------------------------ |
| `Promise.race([fetchPrice(), sleep(500)])`               | `select { case r := <-results: ... case <-time.After(500*time.Millisecond): ... }` |
| `setInterval(fn, 1000)` / `clearInterval`                | `time.NewTicker(time.Second)` / `ticker.Stop()` |
| `setTimeout` / `clearTimeout`                            | `time.NewTimer` / `timer.Stop()`           |
| `AbortController` signal                                 | a `done` channel (and in Lesson 31, `context`) |
| Event loop picks the next ready callback                 | `select` picks a ready case; if several are ready, **randomly** |

### **What you'll learn**

- `select` syntax and how it chooses
- Timeouts with `time.After`
- Random choice between ready cases
- Non-blocking send and receive with `default`
- `for` + `select` loops, and leaving them with labeled `break`
- Tickers and timers
- Stopping goroutines with a `done` channel
- "Send, or give up": fixing Lesson 29's goroutine leak
- Switching cases off with nil channels
- **Project:** the price checker gets a deadline and progress updates

## **1. `select` basics**

`select` waits on several channel operations and runs the **first one that's ready**:

```go
email := make(chan string)
sms := make(chan string)

go func() { time.Sleep(30 * time.Millisecond); sms <- "SMS: code 4821" }()
go func() { time.Sleep(60 * time.Millisecond); email <- "Email: welcome" }()

for range 2 {
	select {
	case m := <-email:
		fmt.Println("got", m)
	case m := <-sms:
		fmt.Println("got", m)
	}
}
```

```
got SMS: code 4821
got Email: welcome
```

How it works:

- Each `case` is a channel **send** (`ch <- v`) or **receive** (`v := <-ch`, `v, ok := <-ch`, `<-ch`)
- `select` **blocks** until at least one case can proceed, then runs **exactly one** case
- Then it's finished. To keep handling messages, put it in a loop (Section 4)

The SMS arrived first (30ms), so its case ran first, even though `email` is listed first. **Order in the source doesn't matter**, only readiness.

A `select` with no cases, `select {}`, blocks forever. You'll occasionally see it at the end of `main` in programs whose real work happens in other goroutines.

## **2. Timeouts with `time.After`**

`time.After(d)` returns a channel that receives a value after `d`. Put it in a `select` next to the real work:

```go
// slowCall pretends to be a network call that takes d.
func slowCall(d time.Duration, result string) <-chan string {
	out := make(chan string, 1) // buffer 1: the goroutine can finish even if nobody reads (Lesson 29)
	go func() {
		time.Sleep(d)
		out <- result
	}()
	return out
}

select {
case r := <-slowCall(50*time.Millisecond, "fast answer"):
	fmt.Println(r) // fast answer
case <-time.After(100 * time.Millisecond):
	fmt.Println("timed out")
}

select {
case r := <-slowCall(300*time.Millisecond, "slow answer"):
	fmt.Println(r)
case <-time.After(100 * time.Millisecond):
	fmt.Println("timed out after 100ms") // ← this one
}
```

This is `Promise.race`. Notice the buffer of 1 in `slowCall`: after a timeout nobody reads `out`, and without the buffer the goroutine would be stuck forever trying to send. That's Lesson 29's leak.

### **One deadline vs. a timeout per wait**

Where you create the `time.After` channel matters inside a loop:

```go
// A: a new 1s timer EVERY time round the loop → "1s of silence"
for {
	select {
	case msg := <-messages:
		handle(msg)
	case <-time.After(time.Second): // resets whenever a message arrives
		return
	}
}

// B: ONE timer for the whole loop → "stop after 1s in total"
deadline := time.After(time.Second)
for {
	select {
	case msg := <-messages:
		handle(msg)
	case <-deadline:
		return
	}
}
```

Both are useful: A is an **idle timeout** (close a connection that has gone quiet), B is a **total deadline** (a request must finish within 1s). Pick deliberately. The project uses B.

(Older Go code avoided `time.After` in loops because each call kept a timer in memory until it fired. Since Go 1.23, unused timers are garbage collected, so with `go 1.23+` in `go.mod` this is no longer a leak.)

## **3. When several cases are ready: random choice**

If more than one case is ready, `select` picks one **at random**:

```go
a := make(chan string, 100)
b := make(chan string, 100)
for range 100 {
	a <- "a"
	b <- "b"
}

counts := map[string]int{}
for range 100 {
	select {
	case v := <-a:
		counts[v]++
	case v := <-b:
		counts[v]++
	}
}
// roughly half from a and half from b; never always the first case
```

The randomness is deliberate: it stops one busy channel from starving the others. But it means:

- **Don't rely on case order for priority.** Listing `case <-urgent:` first does **not** make it win
- **Output order can change between runs** when events happen at the same moment. While building this lesson's project, a ticker tick and a supplier's answer both arrived at exactly 400ms, and their printed order changed from run to run until the tick interval was moved

If you really need a priority, check the important channel first in its own `select` with `default` (next section), then fall through to the general `select`.

## **4. Non-blocking operations with `default`**

A `select` with a `default` case **never blocks**: if no other case is ready **right now**, `default` runs.

### **Try to send: drop if full**

```go
jobs := make(chan string, 2)
for _, j := range []string{"j1", "j2", "j3"} {
	select {
	case jobs <- j:
		fmt.Println("queued", j)
	default:
		fmt.Println("queue full, dropped", j)
	}
}
```

```
queued j1
queued j2
queue full, dropped j3
```

Useful for metrics, logging or "best effort" notifications, where dropping is better than slowing down the main work.

### **Try to receive: don't wait**

```go
select {
case j := <-jobs:
	fmt.Println("took", j) // took j1
default:
	fmt.Println("nothing to do")
}
```

**Warning:** a `for` loop around a `select` with `default` and **nothing else that waits** spins the CPU at 100%, checking over and over. Use `default` for a single check, not as a waiting loop.

## **5. `for` + `select` loops**

Most real uses of `select` sit inside a `for` loop that handles events until something says stop.

### **Tickers: repeat every N**

`time.NewTicker(d)` delivers a value on `ticker.C` every `d`:

```go
ticker := time.NewTicker(50 * time.Millisecond)
defer ticker.Stop() // ALWAYS stop tickers you create
deadline := time.After(180 * time.Millisecond)
start := time.Now()

loop:
	for {
		select {
		case t := <-ticker.C:
			fmt.Printf("tick at %v\n", t.Sub(start).Round(10*time.Millisecond))
		case <-deadline:
			fmt.Println("stop")
			break loop
		}
	}
```

```
tick at 50ms
tick at 100ms
tick at 150ms
stop
```

**`break loop` needs the label.** A plain `break` inside `select` only leaves the `select`, exactly like `switch` (Lesson 17 Section 8C), and the `for` would run forever. You can also `return` if the loop is the end of a function.

Use tickers for heartbeats, progress updates, polling, flushing logs every few seconds, or cleaning expired cache entries. A stopped ticker sends no more ticks. `defer ticker.Stop()` releases it when the function ends.

### **Timers: once, and cancellable**

`time.NewTimer(d)` is a `time.After` you can **stop** or **reset**:

```go
timer := time.NewTimer(time.Hour)
fmt.Println("stopped before firing:", timer.Stop()) // stopped before firing: true
```

`timer.Stop()` returns `true` if it stopped the timer before it fired. `timer.Reset(d)` restarts it. Use a `Timer` instead of `time.After` when you need to cancel the timeout, or restart it on activity (an idle timeout).

## **6. Stopping goroutines: the `done` channel**

A goroutine running a loop needs a way to be told "stop". The classic Go answer: a `done` channel that the **owner closes**. Closing works as a **broadcast**: every goroutine receiving from it wakes up at once (a closed channel is always ready, Lesson 29).

```go
done := make(chan struct{})

worker := func(id int) {
	for i := 0; ; i++ {
		select {
		case <-done: // closed? stop.
			fmt.Printf("worker %d: stopping after %d steps\n", id, i)
			return
		default: // not closed: keep working
		}
		time.Sleep(20 * time.Millisecond) // one step of work
	}
}

finished := make(chan struct{})
go func() { worker(1); close(finished) }()

time.Sleep(110 * time.Millisecond)
close(done) // tell the worker to stop
<-finished  // wait until it actually has
```

```
worker 1: stopping after 6 steps
```

(The exact step count depends on timing: about 5 or 6.)

Two separate signals are involved: `done` goes **to** the worker ("please stop"), and `finished` comes **back** ("I've stopped"). Lesson 31's `context` package is a standard, richer version of the `done` channel, and it's what you'll use in real code. Understanding `done` first makes `context` easy.

## **7. "Send, or give up": fixing Lesson 29's leak**

Lesson 29's price stream leaked goroutines when the receiver stopped early: senders blocked forever on `out <- result`. With `select`, a sender can wait for **either** a receiver **or** the stop signal:

```go
before := runtime.NumGoroutine()
out := make(chan int) // unbuffered
stop := make(chan struct{})

for i := range 3 {
	go func() {
		select {
		case out <- i: // someone received it
		case <-stop: // nobody wants it any more: exit
		}
	}()
}

fmt.Println("first:", <-out >= 0) // take ONE value, ignore the rest
close(stop)
time.Sleep(20 * time.Millisecond)
fmt.Println("goroutines left:", runtime.NumGoroutine()-before) // goroutines left: 0
```

Two goroutines never got to send, but they didn't leak: `close(stop)` made their `<-stop` case ready, and they exited. This works with an **unbuffered** channel and any number of senders. It's the general fix that a buffer only approximates.

**Rule:** a goroutine that sends on a channel which might stop being read should send inside a `select` that also watches a stop signal.

## **8. Nil channels switch cases off**

Lesson 29: sending to or receiving from a `nil` channel blocks forever. In a `select`, a case that can never proceed is simply **never chosen**. So setting a channel variable to `nil` **turns its case off**.

That solves a real problem: reading from two channels until **both** are closed. A closed channel is always ready, so without this, the loop would spin on the closed one:

```go
c1 := make(chan int)
c2 := make(chan int)
go func() { defer close(c1); for i := range 3 { c1 <- i } }()       // 0, 1, 2
go func() { defer close(c2); for i := range 2 { c2 <- i * 100 } }() // 0, 100

sum := 0
for c1 != nil || c2 != nil { // until both are switched off
	select {
	case v, ok := <-c1:
		if !ok {
			c1 = nil // closed: never select this case again
			fmt.Println("c1 closed")
			continue
		}
		sum += v
	case v, ok := <-c2:
		if !ok {
			c2 = nil
			fmt.Println("c2 closed")
			continue
		}
		sum += v
	}
}
fmt.Println("sum:", sum) // sum: 103
```

(Which channel closes first depends on timing, so the two "closed" lines can swap.)

The same trick can **pause** a case: set the channel to `nil` while a buffer is full, then set it back when there's room.

## **9. Practical project — Price check with a deadline**

The price checker again, with the problems from Lessons 27 and 29 fixed:

- **Results stream in** (Lesson 29)
- **One overall deadline**: whatever has arrived after 500ms is the answer. A new supplier, SlowCorp, is the cheapest but takes 2 seconds
- **Progress updates** from a ticker while waiting
- **No leaked senders**: each sender uses "send, or give up" with a `done` channel

```go
package main

import (
	"errors"
	"fmt"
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

var ErrNotStocked = errors.New("not stocked")

func quote(s Supplier, sku string) (int, error) {
	time.Sleep(s.Latency) // can't be interrupted (Lesson 31 fixes that)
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

// quoteStream sends each result as soon as it's ready. When done is closed,
// senders stop waiting to send and exit, so an early-stopping receiver
// never leaks blocked goroutines (Lesson 29's problem, now with select).
func quoteStream(done <-chan struct{}, suppliers []Supplier, sku string) <-chan Result {
	out := make(chan Result) // unbuffered on purpose
	var wg sync.WaitGroup
	for _, s := range suppliers {
		wg.Go(func() {
			price, err := quote(s, sku)
			select {
			case out <- Result{s.Name, price, err}:
			case <-done: // nobody is listening any more: give up
			}
		})
	}
	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}

func since(start time.Time) string {
	return fmt.Sprintf("%4dms", time.Since(start).Round(25*time.Millisecond).Milliseconds())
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

	before := runtime.NumGoroutine()
	start := time.Now()
	done := make(chan struct{})
	results := quoteStream(done, suppliers, "LAP-1")

	deadline := time.After(500 * time.Millisecond) // one deadline for the whole check
	progress := time.NewTicker(175 * time.Millisecond)
	defer progress.Stop()

	answered := map[string]bool{}
	var best Result

collect:
	for {
		select {
		case r, ok := <-results:
			if !ok {
				fmt.Printf("%s  all suppliers answered\n", since(start))
				break collect
			}
			answered[r.Supplier] = true
			if r.Err != nil {
				fmt.Printf("%s  %-10s error: %v\n", since(start), r.Supplier, r.Err)
				continue
			}
			fmt.Printf("%s  %-10s ৳%d\n", since(start), r.Supplier, r.Price)
			if best.Supplier == "" || r.Price < best.Price {
				best = r
			}

		case <-progress.C:
			fmt.Printf("%s  … %d of %d answered\n", since(start), len(answered), len(suppliers))

		case <-deadline:
			fmt.Printf("%s  deadline reached\n", since(start))
			break collect
		}
	}
	close(done) // tell remaining senders to give up

	var missing []string
	for _, s := range suppliers {
		if !answered[s.Name] {
			missing = append(missing, s.Name)
		}
	}
	slices.Sort(missing)
	fmt.Printf("\nbest: %s at ৳%d (no answer from %v)\n", best.Supplier, best.Price, missing)

	fmt.Printf("goroutines still running right after: %d\n", runtime.NumGoroutine()-before)
	time.Sleep(1700 * time.Millisecond) // wait until SlowCorp's quote() returns
	fmt.Printf("goroutines still running 1.7s later:  %d\n", runtime.NumGoroutine()-before)
}
```

### **Run the project**

```
go run .
go run -race .
```

Output:

```
 100ms  QuickParts ৳76200
 150ms  GadgetBD   ৳75900
 175ms  … 2 of 6 answered
 250ms  CompuMart  error: LAP-1 not stocked
 300ms  MegaStore  ৳73800
 350ms  … 4 of 6 answered
 400ms  TechZone   ৳74500
 500ms  deadline reached

best: MegaStore at ৳73800 (no answer from [SlowCorp])
goroutines still running right after: 2
goroutines still running 1.7s later:  0
```

`go run -race .` reports no races.

### **What did we practice?**

- **One `select` waits on three kinds of event**: a result, a progress tick, and the deadline. That's impossible with plain channel receives
- **`r, ok := <-results`** distinguishes "a result" from "the channel was closed" (every supplier answered before the deadline). Here the deadline won instead, because SlowCorp is still working
- **`break collect`**: a labeled break out of `for` + `select` (Section 5)
- **The deadline is created once**, before the loop: a total deadline, not an idle timeout (Section 2)
- **The ticker is stopped** with `defer progress.Stop()`
- **`close(done)` after the loop** releases any sender that's ready to send but has no receiver. With an **unbuffered** channel, nothing leaks
- **The page answers in 500ms** instead of 2 seconds, and says which supplier is missing

### **The remaining problem**

Look at the last two lines. Right after the deadline, **2 goroutines are still running**: SlowCorp's goroutine, still inside `time.Sleep` in `quote()`, and the closer waiting for it. Only 1.7 seconds later, when `quote()` finally returns and the sender sees `done` closed, do they exit.

The `done` channel stopped them from **waiting to send**, but it couldn't stop the **work itself**: `quote()` doesn't know about `done`. In real code, that work is an HTTP request or a database query that keeps running, using a connection and memory, after nobody wants its answer.

To cancel the work itself, every function in the chain must accept a cancellation signal and pass it down, including the HTTP client and database driver. That standard signal is **`context.Context`**: Lesson 31.

## **10. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| `break` inside `select` to leave a `for` loop            | Labeled `break`, or `return` |
| Expecting the first `case` to have priority              | Cases are chosen randomly when several are ready |
| `for { select { ... default: } }` with nothing that blocks | Busy loop at 100% CPU; remove `default` or block somewhere |
| `time.After` inside a loop when you wanted one total deadline | Create the deadline channel once, before the loop |
| Forgetting `ticker.Stop()`                               | `defer ticker.Stop()` right after `NewTicker` |
| A timed-out operation's goroutine blocked forever on send | Buffer of 1, or "send, or give up" with `done` |
| Spinning on a closed channel in a `select` loop          | Set it to `nil` once `ok` is false |
| Closing `done` more than once (several stoppers)         | One owner closes it; or `sync.OnceFunc(func() { close(done) })` |
| Assuming a `done` channel stops the work itself          | It only stops code that checks it; real cancellation needs `context` (Lesson 31) |

## **11. Practice exercises**

### **Exercise 1 — First response wins**

You have three copies of the same API (replicas) with latencies of 120ms, 80ms and 200ms. Query all three at once and use **the first** answer, with an overall timeout of 100ms. Then change the timeout to 50ms. Make sure the slower replicas can't leak (buffer or `done`).

### **Exercise 2 — Idle timeout**

Simulate a chat connection: a goroutine sends messages at random intervals (50–400ms) on a channel. The receiver prints each message and disconnects after **300ms of silence** (Section 2, pattern A). Print how many messages arrived before the disconnect.

### **Exercise 3 — Heartbeat**

Write a worker that processes 10 jobs (each 70–150ms) and sends a `"still alive"` heartbeat on a separate channel every 100ms while it works. `main` prints both the results and the heartbeats with a single `for`+`select` loop, and stops when the results channel closes. Who stops the ticker?

### **Exercise 4 — Rate-limited sending**

Send 10 emails, but **at most one every 100ms**, using a `time.Ticker`: wait for a tick before each send. Add a `done` channel so `main` can stop the sender after 450ms. How many emails were sent?

### **Exercise 5 — Merge until both close**

Write `merge(a, b <-chan int) <-chan int` that forwards values from both inputs into one output, **without** a WaitGroup, using one goroutine with a `select` and the nil-channel trick. It closes the output when both inputs are closed. Test it with inputs of different lengths under `-race`.

### **Exercise 6 — Priority**

Two channels: `urgent` and `normal`, both receiving many messages. Write a loop that **always** handles waiting urgent messages before normal ones, even though `select` picks randomly. (Hint: a first `select` with only `urgent` and `default`.)

### **Bonus — Extend the deadline checker**

1. Make the deadline a command-line flag (`-timeout 500ms`, using `flag.Duration`, Lesson 19)
2. Stop early, **before** the deadline, once you have 3 valid quotes. Check that nothing leaks
3. Add an "early best" rule: if any quote is below ৳74,000, return it immediately, closing `done`

## **Phase 4 progress**

**Concurrency**

# **4/7**

- 27\. Goroutines ✅
- 28\. Synchronization ✅
- 29\. Channels ✅
- 30\. `select` ✅
- 31\. `context`
- 32\. Concurrency Patterns
- 33\. Concurrency Bugs + Phase 4 capstone

Next lesson — **Lesson 31: `context`**: the standard way to carry cancellation and deadlines through a whole call chain. `context.WithCancel`, `WithTimeout`, `WithDeadline`, `ctx.Done()` and `ctx.Err()`, passing `ctx` as the first parameter, making `quote()` itself stop when the deadline passes, and context values (and why to use them sparingly).
