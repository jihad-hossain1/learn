# **Phase 4 — Concurrency**

## **Lesson 29: Channels**

Phase 4

Lesson 29 of 33 (Phase 4: 3 of 7)

Intermediate → Advanced

Lesson 28 coordinated goroutines by **sharing** memory and protecting it with locks. Channels are the other way: goroutines **send values to each other**. A value sent on a channel is handed over, so only one goroutine has it at a time, and nothing needs to be locked.

> *"Don't communicate by sharing memory; share memory by communicating."* — Go proverb

Channels are Go's most distinctive feature. They connect goroutines into pipelines, deliver results as soon as they're ready, signal "stop" or "done", and limit how much runs at once. Lessons 30–33 are built on them.

Node.js comparison:

| Node.js                                         | Go                                          |
| ----------------------------------------------- | ------------------------------------------- |
| `EventEmitter` / a stream emitting values       | A channel: `ch <- v` to send, `<-ch` to receive |
| `for await (const x of asyncIterable)`          | `for x := range ch`                         |
| `stream.end()`                                  | `close(ch)`                                 |
| An async generator `async function*`            | A function that returns `<-chan T` and fills it in a goroutine |
| Back-pressure in streams                        | A full (or unbuffered) channel makes the sender wait |
| `Promise` resolved once                         | A channel that receives one value, or is closed |

### **What you'll learn**

- Creating channels, sending and receiving
- Unbuffered channels: a send waits for a receiver
- Buffered channels: a queue with a fixed size
- `close`, `range` over a channel, and `v, ok := <-ch`
- Channel direction types: `chan<- T` and `<-chan T`
- Who owns a channel, and who closes it
- Patterns: done signals, generators, pipelines, many senders, semaphores
- The panics and deadlocks channels can cause
- **Project:** price results streamed as each supplier answers, and a goroutine leak

## **1. Channel basics**

A channel is a typed pipe between goroutines:

```go
ch := make(chan string) // a channel that carries strings

go func() {
	ch <- "hello from a goroutine" // SEND: arrow points INTO the channel
}()

msg := <-ch // RECEIVE: arrow points OUT of the channel
fmt.Println(msg) // hello from a goroutine
```

| Syntax          | Meaning |
| --------------- | ------- |
| `make(chan T)`  | create an unbuffered channel of `T` |
| `make(chan T, n)` | create a buffered channel with room for `n` values |
| `ch <- v`       | send `v` |
| `v := <-ch`     | receive a value |
| `<-ch`          | receive and throw the value away (just wait) |
| `close(ch)`     | no more values will be sent |
| `len(ch)`, `cap(ch)` | values waiting in the buffer, buffer size |

Like maps and slices, a channel value is a **reference**: pass it to functions as `chan T`, never `*chan T`.

### **Results without shared memory**

Lesson 27 collected results with one slice slot per goroutine. With a channel, each goroutine sends its result and `main` receives them:

```go
func square(n int, out chan<- int) {
	out <- n * n
}

results := make(chan int)
for _, n := range []int{2, 3, 4} {
	go square(n, results)
}

total := 0
for range 3 { // we know exactly 3 values will come
	total += <-results
}
fmt.Println("sum of squares:", total) // sum of squares: 29
```

No `WaitGroup`, no mutex: receiving 3 values **is** the waiting. (`chan<- int` in `square`'s signature is a direction type, Section 5.)

## **2. Unbuffered channels: sender and receiver meet**

An **unbuffered** channel (`make(chan T)`) has no storage. A send **waits until another goroutine receives**, and a receive waits until another goroutine sends. The two goroutines **meet** at that moment, a bit like handing someone a package in person.

That makes an unbuffered channel a **synchronization** tool, not just a data pipe:

```go
done := make(chan struct{})

go func() {
	fmt.Println("  worker: working...")
	time.Sleep(50 * time.Millisecond)
	fmt.Println("  worker: done")
	close(done) // signal: finished
}()

<-done // wait for the signal
fmt.Println("main: worker finished")
```

```
  worker: working...
  worker: done
main: worker finished
```

`chan struct{}` is the usual type for **signals**: `struct{}` takes zero bytes (Lesson 18), and the channel carries only "it happened". Closing it is the signal (Section 4).

### **The deadlock you'll hit first**

A send on an unbuffered channel with **nobody** to receive waits forever:

```go
ch := make(chan int)
ch <- 1          // no other goroutine exists to receive
fmt.Println(<-ch)
```

```
fatal error: all goroutines are asleep - deadlock!

goroutine 1 [chan send]:
```

`main` is stuck at the send, and the receive below it can never run. Unbuffered sends and receives must happen in **different** goroutines.

## **3. Buffered channels: a queue**

A **buffered** channel has room for `n` values. A send only waits when the buffer is **full**; a receive only waits when it's **empty**:

```go
queue := make(chan string, 3)
queue <- "a" // doesn't wait: room in the buffer
queue <- "b"
fmt.Println("len:", len(queue), "cap:", cap(queue)) // len: 2 cap: 3
queue <- "c" // still fits
fmt.Println(<-queue, <-queue, <-queue)            // a b c  (first in, first out)
```

| Channel            | Send waits when...         | Use it for |
| ------------------ | -------------------------- | ---------- |
| Unbuffered `(0)`   | until a receiver takes it  | handing over + synchronizing; the safe default |
| Buffered `(n)`     | the buffer is full         | letting a sender run ahead a little; known number of results; semaphores |

Don't add a buffer to "fix" a deadlock or make code faster without knowing why. A buffer **delays** waiting, it doesn't remove it. If the receiver is slower, the buffer fills and the sender waits anyway. Pick buffer sizes for a reason: "there will be exactly N results" or "allow N at once".

## **4. `close`, `range`, and `v, ok`**

`close(ch)` means **"no more values will be sent"**. Receivers can find out:

```go
nums := make(chan int)

go func() {
	for i := range 5 {
		nums <- i * 10
	}
	close(nums) // done sending
}()

for n := range nums { // receives until the channel is closed AND empty
	fmt.Print(n, " ")
}
// 0 10 20 30 40
```

`for v := range ch` is the normal way to receive a stream of values. It ends when the channel is **closed and drained**.

After close, receives **never block**. They return the zero value immediately. The two-value form tells you why:

```go
v, ok := <-nums
fmt.Println("after close:", v, ok) // after close: 0 false
```

`ok` is `false` only when the channel is **closed and empty** (the same `v, ok` idea as maps, Lesson 8, and type assertions, Lesson 21).

Values already in a **buffer** are still delivered after `close`:

```go
buf := make(chan int, 3)
buf <- 1
buf <- 2
close(buf)
for n := range buf {
	fmt.Print(n, " ") // 1 2
}
```

### **Forgetting to close**

```go
ch := make(chan int)
go func() {
	for i := range 3 {
		ch <- i
	}
	// forgot close(ch)
}()
for n := range ch {
	fmt.Println(n)
}
```

```
0
1
2
fatal error: all goroutines are asleep - deadlock!
```

`range` received the three values, then kept waiting for a fourth that would never come. **If a receiver uses `range`, someone must `close` the channel.**

### **Closing rules**

| Action                         | Result |
| ------------------------------ | ------ |
| Send on a closed channel       | `panic: send on closed channel` |
| Close an already closed channel | `panic: close of closed channel` |
| Receive from a closed channel  | zero value, `ok == false`, immediately |
| Close a channel nobody ranges over | fine, not required. Unused channels are garbage collected |

From these rules comes the main guideline: **only the sender closes, and only when it's sure no more sends will happen.** A receiver closing a channel could make a sender panic.

## **5. Direction types: `chan<-` and `<-chan`**

A function parameter or return type can restrict a channel to **one direction**:

| Type          | Read it as         | Allowed |
| ------------- | ------------------ | ------- |
| `chan T`      | "channel of T"     | send and receive |
| `chan<- T`    | "send-only"        | send, close |
| `<-chan T`    | "receive-only"     | receive, `range` |

The arrow shows where data flows relative to `chan`. A `chan T` converts automatically to either one when passed to a function.

```go
func consume(in <-chan int) {
	in <- 5
}
```

```
invalid operation: cannot send to receive-only channel <-chan int in (variable of type <-chan int)
```

Direction types are documentation that the **compiler checks**. They show at a glance which side a function is on, and prevent a consumer from sending or closing by mistake. Use them in every function signature that takes or returns a channel.

## **6. Who owns a channel?**

Most channel bugs (deadlocks, panics, leaks) come from unclear ownership. A simple rule:

> **The goroutine that creates a channel and sends on it owns it. It's the only one that closes it. Everyone else only receives.**

A good way to make ownership obvious is the **generator** pattern: a function creates the channel, starts a goroutine to fill and close it, and returns it **receive-only**:

```go
func generate(nums ...int) <-chan int {
	out := make(chan int)
	go func() {
		defer close(out) // the owner closes, on every path
		for _, n := range nums {
			out <- n
		}
	}()
	return out // callers can only receive
}

for n := range generate(1, 2, 3) {
	fmt.Print(n, " ") // 1 2 3
}
```

Callers can't send or close: the types won't let them. The owner closes with `defer`, so it can't forget.

### **Pipelines: chaining stages**

Each stage receives from one channel and sends to its own, which it owns and closes:

```go
func upper(in <-chan string) <-chan string {
	out := make(chan string)
	go func() {
		defer close(out)
		for s := range in { // ends when the PREVIOUS stage closes
			out <- strings.ToUpper(s)
		}
	}()
	return out
}

words := make(chan string)
go func() {
	defer close(words)
	for _, w := range []string{"go", "is", "fun"} {
		words <- w
	}
}()

for w := range upper(words) {
	fmt.Print(w, " ") // GO IS FUN
}
```

When the first stage closes, `upper`'s `range` ends, it closes its own channel, and the next `range` ends: closing **flows down the pipeline**. Lesson 32 builds bigger pipelines with this.

### **Many senders: close after a `WaitGroup`**

If several goroutines send on one channel, none of them can close it: the others might still send. Use a **separate closer goroutine** that waits for all senders:

```go
out := make(chan string)
var wg sync.WaitGroup
for _, name := range []string{"A", "B", "C"} {
	wg.Go(func() {
		out <- "worker " + name
	})
}

go func() {
	wg.Wait()  // all senders are done...
	close(out) // ...so closing is safe now
}()

for s := range out {
	fmt.Println(s) // three messages, then the loop ends
}
```

This **WaitGroup + closer goroutine** is one of the most used patterns in Go. Memorize its shape. (Why a goroutine? If `main` called `wg.Wait()` itself before the `range`, the senders would block on the unbuffered channel with nobody receiving: deadlock.)

## **7. Buffered channel as a semaphore**

A buffered channel's capacity can limit **how many goroutines do something at once**: for example, at most 2 downloads at a time.

```go
sem := make(chan struct{}, 2) // 2 "permits"

for range 6 {
	wg.Go(func() {
		sem <- struct{}{}        // take a permit (waits if both are taken)
		defer func() { <-sem }() // give it back when done
		download()               // at most 2 goroutines are here at once
	})
}
wg.Wait()
// max running at once: 2
```

All 6 goroutines start, but only 2 pass the `sem <-` line at a time. Use this to avoid overloading a database, an API with rate limits, or your own memory. Lesson 32 compares it with worker pools.

## **8. Nil channels**

The zero value of a channel type is `nil`. Sending to or receiving from a nil channel **blocks forever**:

```go
var ch chan int // nil: never made with make
<-ch
```

```
fatal error: all goroutines are asleep - deadlock!

goroutine 1 [chan receive (nil chan)]:
```

Usually that's a bug: forgot `make`. But in Lesson 30, you'll use it **on purpose**: setting a channel to `nil` inside a `select` switches that case off.

## **9. Channels or mutex?**

| Use a **channel** when...                                  | Use a **mutex** when...                              |
| ---------------------------------------------------------- | ---------------------------------------------------- |
| Passing **ownership** of data from one goroutine to another (results, jobs) | Several goroutines read/update **shared state** in place (counter, cache, map) |
| Streaming values: pipelines, producer → consumer           | The state stays put; goroutines visit it              |
| Signalling events: done, stop, "result ready"              | The critical section is small and simple              |
| Limiting concurrency (semaphore)                           |                                                      |

If you find yourself using a channel just to protect a counter, a mutex or atomic is simpler. If you find yourself building a queue out of a mutex and a slice, a channel is simpler.

## **10. Practical project — Live supplier prices**

Lesson 27's price checker waited for **all** suppliers before showing anything. Now each supplier's goroutine **sends** its result on a channel the moment it's ready, and `main` uses results **as they arrive**.

Part 2 shows a real-world question: "I only need the first 2 valid quotes." What happens to the suppliers you stop listening to?

```go
package main

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
)

// ===== Fake suppliers (same as Lesson 27) =====

type Supplier struct {
	Name    string
	Latency time.Duration
	Price   int // 0 = doesn't stock it
}

var ErrNotStocked = errors.New("not stocked")

func quote(s Supplier, sku string) (int, error) {
	time.Sleep(s.Latency)
	if s.Price == 0 {
		return 0, fmt.Errorf("%s: %s %w", s.Name, sku, ErrNotStocked)
	}
	return s.Price, nil
}

type Result struct {
	Supplier string
	Price    int
	Err      error
}

// ===== The stream: results arrive on a channel as soon as each is ready =====

// quoteStream starts one goroutine per supplier and returns a receive-only
// channel. It OWNS the channel: it creates it, and closes it when every
// sender is done. bufferSize decides whether senders can finish without
// a receiver.
func quoteStream(suppliers []Supplier, sku string, bufferSize int) <-chan Result {
	out := make(chan Result, bufferSize)
	var wg sync.WaitGroup
	for _, s := range suppliers {
		wg.Go(func() {
			price, err := quote(s, sku)
			out <- Result{Supplier: s.Name, Price: price, Err: err}
		})
	}
	go func() {
		wg.Wait()  // when every sender has finished...
		close(out) // ...close, so the receiver's range loop ends
	}()
	return out
}

var suppliers = []Supplier{
	{"TechZone", 400 * time.Millisecond, 74500},
	{"GadgetBD", 150 * time.Millisecond, 75900},
	{"CompuMart", 250 * time.Millisecond, 0},
	{"QuickParts", 100 * time.Millisecond, 76200},
	{"MegaStore", 300 * time.Millisecond, 73800},
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%4dms", d.Round(50*time.Millisecond).Milliseconds())
}

func main() {
	// --- 1. Use every result the moment it arrives ---
	fmt.Println("== live results ==")
	start := time.Now()
	best := Result{}
	for r := range quoteStream(suppliers, "LAP-1", 0) {
		at := ms(time.Since(start))
		if r.Err != nil {
			fmt.Printf("%s  %-10s error: %v\n", at, r.Supplier, r.Err)
			continue
		}
		mark := ""
		if best.Supplier == "" || r.Price < best.Price {
			best, mark = r, "  ← best so far"
		}
		fmt.Printf("%s  %-10s ৳%d%s\n", at, r.Supplier, r.Price, mark)
	}
	fmt.Printf("%s  done: best is %s at ৳%d\n", ms(time.Since(start)), best.Supplier, best.Price)

	// --- 2. "Good enough": stop after the first 2 valid quotes ---
	for _, size := range []int{0, len(suppliers)} {
		before := runtime.NumGoroutine()
		start = time.Now()
		var got []Result
		for r := range quoteStream(suppliers, "LAP-1", size) {
			if r.Err == nil {
				got = append(got, r)
			}
			if len(got) == 2 {
				break // stop reading: we have enough
			}
		}
		fmt.Printf("\n== first 2 quotes, buffer %d ==\n", size)
		fmt.Printf("got %s ৳%d and %s ৳%d after %s\n",
			got[0].Supplier, got[0].Price, got[1].Supplier, got[1].Price, ms(time.Since(start)))

		time.Sleep(500 * time.Millisecond) // give the slower suppliers time to finish
		fmt.Printf("goroutines left behind: %d\n", runtime.NumGoroutine()-before)
	}
}
```

### **Run the project**

```
go run .
```

Output:

```
== live results ==
 100ms  QuickParts ৳76200  ← best so far
 150ms  GadgetBD   ৳75900  ← best so far
 250ms  CompuMart  error: CompuMart: LAP-1 not stocked
 300ms  MegaStore  ৳73800  ← best so far
 400ms  TechZone   ৳74500
 400ms  done: best is MegaStore at ৳73800

== first 2 quotes, buffer 0 ==
got QuickParts ৳76200 and GadgetBD ৳75900 after  150ms
goroutines left behind: 4

== first 2 quotes, buffer 5 ==
got QuickParts ৳76200 and GadgetBD ৳75900 after  150ms
goroutines left behind: 0
```

### **What did we practice?**

- **Results stream in**: QuickParts' price is usable after 100ms instead of after 400ms. A web page could show it immediately
- **Arrival order** (100, 150, 250, 300, 400ms) instead of supplier order: each goroutine sends when **it** is done
- **`quoteStream` owns the channel**: it creates it, its goroutines send, and its closer goroutine (`wg.Wait()` then `close`) closes it. Callers get a **receive-only** `<-chan Result` and simply `range` over it
- **Breaking out early**: Part 2 stops reading after 2 quotes, at 150ms

### **The goroutine leak**

Look at **"goroutines left behind"**:

- **Buffer 0 (unbuffered): 4 goroutines leaked.** After `main` stopped receiving, CompuMart, MegaStore and TechZone finished their work and tried to send, but nobody would ever receive. They're **blocked forever**. The closer goroutine is stuck too, waiting for them in `wg.Wait()`. In a server that runs this on every request, the leaks pile up until memory runs out
- **Buffer 5 (one slot per supplier): 0 leaked.** Every sender has a guaranteed slot, so it sends, returns, and the closer closes. Nobody needs to receive the extra values; the unused channel is garbage collected

**Rule:** if a receiver might stop early, make sure senders can still finish. A buffer sized to the number of senders is the simplest fix. Lesson 31 shows the general fix: **cancelling** the senders with `context`, so slow suppliers stop working, not just stop being waited for.

**What's still missing**: a timeout. If TechZone took 30 seconds, Part 1 would wait 30 seconds. You can't wait on "a result **or** a timer" with what you know yet. That's exactly what `select` does, in Lesson 30.

## **11. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Send and receive on an unbuffered channel in the same goroutine | Do them in different goroutines |
| `range ch` but nobody closes `ch`                        | The sender closes when done |
| Receiver closes the channel                              | Only the sender (owner) closes |
| Several senders, one of them closes                      | `WaitGroup` + a separate closer goroutine |
| Closing twice / sending after close                      | One owner, `defer close(out)` in one place |
| Receiver stops early; unbuffered senders block forever (leak) | Buffer = number of senders, or cancel them (Lesson 31) |
| Using `chan T` everywhere                                | `<-chan T` / `chan<- T` in function signatures |
| A buffer added "to make it work"                         | Understand who waits for whom; size buffers on purpose |
| `var ch chan T` without `make`                           | `ch := make(chan T)` |
| A channel used just to guard a counter                   | `sync/atomic` or a mutex |

## **12. Practice exercises**

### **Exercise 1 — Ping-pong**

Two goroutines, `ping` and `pong`, pass a counter back and forth over two unbuffered channels 10 times, each printing what it got. `main` waits on a `done` channel. Why do you need two channels and not one?

### **Exercise 2 — Generator stages**

Write three stages: `numbers(n int) <-chan int` (1..n), `filterEven(in <-chan int) <-chan int`, and `square(in <-chan int) <-chan int`. Chain them and sum the result for `n = 100`. Every stage must close its own output. Check with `-race`.

### **Exercise 3 — Word counter**

Read a text file line by line in one goroutine (send lines on a channel), count words in **4** worker goroutines (each sends a `map[string]int` of its counts when its input closes), and merge the maps in `main`. Who closes which channel?

### **Exercise 4 — Find the bugs**

This program looks fine, and usually works. Run 200 times, it printed all five squares 175 times and crashed with `panic: send on closed channel` 25 times. Explain why it can panic, why it usually doesn't, and fix it so it can never fail:

```go
func main() {
	results := make(chan int)
	for i := range 5 {
		go func() {
			results <- i * i
			if i == 4 {
				close(results)
			}
		}()
	}
	for r := range results {
		fmt.Println(r)
	}
}
```

### **Exercise 5 — Limited downloads**

Simulate downloading 20 files (each sleeps 50–200ms) with **at most 3 at a time** using a buffered-channel semaphore. Send each `{name, took}` result on a results channel, and print them as they arrive. Track the maximum number running at once (Lesson 28's atomics) to prove the limit holds.

### **Exercise 6 — Fix the leak without a buffer**

Keep Part 2 of the project with an **unbuffered** channel, but add a `done chan struct{}` parameter to `quoteStream`. `main` closes `done` when it stops reading. Senders must then stop trying to send. (Hint: you need to wait on "send succeeded" **or** "done closed". You can't do that yet without `select`. Write down what you'd need, then come back after Lesson 30.)

### **Bonus — Extend the price stream**

1. Run the stream for **three products** at once, and merge the three result channels into **one** channel (a "fan-in": one goroutine per input channel forwarding into the output, plus a WaitGroup closer)
2. Print a running "best so far" per product as results arrive
3. Make `quoteStream` take a `chan<- Result` parameter instead of returning a channel. Which design makes ownership clearer?

## **Phase 4 progress**

**Concurrency**

# **3/7**

- 27\. Goroutines ✅
- 28\. Synchronization ✅
- 29\. Channels ✅
- 30\. `select`
- 31\. `context`
- 32\. Concurrency Patterns
- 33\. Concurrency Bugs + Phase 4 capstone

Next lesson — **Lesson 30: `select`**: wait on several channels at once. Timeouts with `time.After`, tickers for repeated work, non-blocking sends and receives with `default`, and switching cases off with nil channels. The price checker finally gets a deadline.
