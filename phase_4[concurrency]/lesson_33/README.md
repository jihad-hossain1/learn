# **Phase 4 — Concurrency**

## **Lesson 33: Concurrency Bugs + Phase 4 Capstone**

Phase 4

Lesson 33 of 33 (Phase 4: 7 of 7)

Advanced

Concurrency bugs are different from other bugs. The code looks right, works on your laptop and passes its tests. Then it fails once a week in production, and running it again shows nothing.

You can't find them reliably by "running it a few times". You find them by knowing **what each kind looks like** and **which tool catches it**. There are only four kinds to learn:

| Bug                | What you see                                          | Main tool |
| ------------------ | ----------------------------------------------------- | --------- |
| **Deadlock**       | The program (or one request) hangs forever            | The goroutine dump |
| **Goroutine leak** | Memory grows slowly until the program is killed       | Goroutine count and profiles |
| **Data race**      | Wrong numbers, corrupted data, random crashes         | `-race` |
| **Race condition** | Wrong results, and `-race` reports **nothing**        | Careful reading |

Compared with Node.js: your JavaScript runs on one thread, so a data race on a normal variable can't happen. The other three can. A promise that never resolves is a leak, and "check the stock, `await`, then update it" is a race condition. Section 4 will look familiar.

### **What you'll learn**

- Reading a deadlock message and a goroutine dump
- Lock ordering
- Finding goroutine leaks with a count and with profiles
- Reading a `-race` report, and what it can't find
- What `go vet` finds for free
- A checklist for reviewing concurrent code
- **Phase 4 capstone:** a concurrent URL health checker

## **1. Deadlocks**

A deadlock is when goroutines wait for each other and none can continue.

### **The simple kind**

```go
ch := make(chan int)
ch <- 1 // nobody can receive: main itself is stuck here
fmt.Println(<-ch)
```

```
fatal error: all goroutines are asleep - deadlock!

goroutine 1 [chan send]:
main.main()
	.../main.go:7 +0x36
exit status 2
```

Read it from the brackets: goroutine 1 is stuck in a **`chan send`**, at **line 7**. The word in brackets tells you what it's waiting for:

| In brackets                                      | Usual cause |
| ------------------------------------------------ | --- |
| `chan send`                                      | Nobody receives any more |
| `chan receive`                                   | Nobody sends, or the channel was never closed (`range`) |
| `select`                                         | No case can become ready |
| `sync.Mutex.Lock`                                | Someone holds the lock and doesn't release it |
| `sync.WaitGroup.Wait`                            | A goroutine never finished, or `Add` without `Done` |

### **Lock ordering**

Two transfers in opposite directions, at the same time:

```go
type Account struct {
	mu      sync.Mutex
	ID      int
	Balance int
}

func transfer(from, to *Account, amount int) {
	from.mu.Lock()
	defer from.mu.Unlock()
	time.Sleep(10 * time.Millisecond) // makes the bug show up every time
	to.mu.Lock()
	defer to.mu.Unlock()
	from.Balance -= amount
	to.Balance += amount
}

a := &Account{ID: 1, Balance: 100}
b := &Account{ID: 2, Balance: 100}
var wg sync.WaitGroup
wg.Go(func() { transfer(a, b, 10) }) // locks a, wants b
wg.Go(func() { transfer(b, a, 20) }) // locks b, wants a
wg.Wait()
fmt.Println(a.Balance, b.Balance)
```

```
fatal error: all goroutines are asleep - deadlock!

goroutine 1 [sync.WaitGroup.Wait]:
...
goroutine 19 [sync.Mutex.Lock]:
...
main.transfer(...)
	.../main.go:19 +0x9c
...
goroutine 20 [sync.Mutex.Lock]:
...
main.transfer(...)
	.../main.go:19 +0x9c
```

Two goroutines waiting in `Lock` on the same line is the classic sign. Without the `Sleep`, this could work a million times before it hangs.

**The fix: always take locks in the same order**, for example by ID:

```go
first, second := from, to
if first.ID > second.ID {
	first, second = second, first
}
first.mu.Lock()
defer first.mu.Unlock()
second.mu.Lock()
defer second.mu.Unlock()
```

```
110 90
```

Now both goroutines want account 1 first. One gets it, and the other waits its turn. (Transferring from an account to **itself** would still hang, because Go's mutexes can't be locked twice by the same goroutine. Reject that case at the start.)

Better still, avoid holding two locks. And never do slow work, such as an HTTP call or a channel send, while holding a lock.

### **The hidden kind**

Go only prints `all goroutines are asleep` when **every** goroutine is stuck. In a web server, something is always able to run, so two stuck requests just hang silently. To see what a hanging program is doing, make it print all its goroutines:

- Press **Ctrl+\\** in its terminal, or run `kill -QUIT <pid>`. The program prints every goroutine's stack and exits
- In a server, use `net/http/pprof` to get the same without stopping it (Lesson 58)

Then look for several goroutines stuck on the same line.

## **2. Goroutine leaks**

A leaked goroutine waits for something that will never happen. It's never garbage collected, and neither is anything it refers to.

```go
func search(query string) (string, error) {
	result := make(chan string)
	go func() {
		time.Sleep(50 * time.Millisecond)
		result <- "found " + query // stuck forever after a timeout
	}()
	select {
	case r := <-result:
		return r, nil
	case <-time.After(10 * time.Millisecond):
		return "", errors.New("timeout")
	}
}
```

The function returns a correct timeout error, so every test passes. But each timeout leaves a goroutine behind. Count them, then ask **where** they are, using the `runtime/pprof` package:

```go
for range 100 {
	search("laptop")
}
time.Sleep(100 * time.Millisecond)
fmt.Println("goroutines:", runtime.NumGoroutine())
pprof.Lookup("goroutine").WriteTo(os.Stdout, 1)
```

```
goroutines: 101
goroutine profile: total 101
100 @ 0x47f06a 0x41421c 0x413e17 0x4e0849 0x484ec1
#	0x4e0848	main.search.func1+0x68	.../main.go:16
...
```

The profile **groups identical stacks**: 100 goroutines are stuck at the same place, line 16, the send. A big number next to one line of your own code is a leak.

**The fixes**, all from earlier lessons: a buffer of 1 (Lesson 29), "send, or give up" (Lesson 30), or cancelling the work with `context` (Lesson 31, the best one, because the work stops too).

Newer Go versions also have a profile that lists **only** goroutines that can never wake up again. The toolchain on your computer (Go 1.27) has it: `pprof.Lookup("goroutineleak")`. On an older toolchain `Lookup` returns `nil`, so check before using it.

**The question to ask every time you write `go`:** *how does this goroutine end?* If you can't answer in one sentence, you have a leak.

### **Catching leaks in tests**

`testing/synctest` (Go 1.25) runs a test in an isolated "bubble" with a fake clock. If goroutines are left blocked at the end, the test fails:

```go
func TestSearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		search("laptop")
	})
}
```

```
--- FAIL: TestSearch (0.00s)
panic: deadlock: main bubble goroutine has exited but blocked goroutines remain
```

Note the `0.00s`: the sleeps take no real time. Tests get their own phase (Phase 7). For now, remember that this exists.

## **3. Data races**

A **data race** is when two goroutines access the same memory at the same time, at least one of them **writes**, and nothing synchronises them.

```go
visits := 0
var wg sync.WaitGroup
for range 1000 {
	wg.Go(func() {
		visits++ // read, add, write: three steps
	})
}
wg.Wait()
fmt.Println("visits:", visits)
```

Three runs printed 876, 817 and 911. Now with `go run -race .`:

```
WARNING: DATA RACE
Read at 0x00c000126028 by goroutine 10:
  main.main.func1()
      .../main.go:13 +0x2e

Previous write at 0x00c000126028 by goroutine 8:
  main.main.func1()
      .../main.go:13 +0x44

Goroutine 10 (running) created at:
...
Found 2 data race(s)
exit status 66
```

Read a report in this order: **what** the two accesses are (a read and a write), **where** (both on line 13), then **who started** the goroutines.

The fix is a mutex, an atomic, or giving the data to a single goroutine (Lessons 28 and 29).

### **Maps crash**

```go
stock := map[int]int{}
for i := range 100 {
	wg.Go(func() {
		for j := range 10000 {
			stock[j] = i
		}
	})
}
```

```
fatal error: concurrent map writes
```

This is a **fatal error**, not a panic: `recover` can't catch it, and the whole server dies. It's also not guaranteed to be detected, so don't rely on it.

### **What `-race` can and can't do**

- **What it reports is real.** It doesn't give false alarms, so never ignore a report
- **It only sees code that actually runs.** "No races found" means "none in this run", so run your **tests** with it: `go test -race ./...`
- It makes programs several times slower and uses much more memory, so use it in development and CI, not normally in production

"It's only a counter" or "it's only a bool" is no excuse. The compiler may assume there are no races, so the result can be stranger than a slightly old value (Lesson 63).

## **4. Race conditions: when `-race` is silent**

Here every access is protected by a mutex:

```go
type Stock struct {
	mu    sync.Mutex
	count int
}

func (s *Stock) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

func (s *Stock) Remove() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count--
}

s := &Stock{count: 1} // one laptop left
var wg sync.WaitGroup
for range 5 { // five customers
	wg.Go(func() {
		if s.Count() > 0 { // check
			time.Sleep(time.Millisecond) // another goroutine gets in here
			s.Remove() // act
		}
	})
}
wg.Wait()
fmt.Println("broken:", s.Count())
```

```
broken: -4
```

We sold one laptop five times, and `-race` reports **nothing**. There's no data race: each access is locked. But between the check and the action the lock is **released**, and other goroutines get in.

This is called **check-then-act**. The fix is to do both under **one** lock:

```go
// TryRemove checks and changes under ONE lock.
func (s *Stock) TryRemove() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == 0 {
		return false
	}
	s.count--
	return true
}
```

```
fixed: 0
```

**Design rule:** give a type methods for whole **operations** (`TryRemove`, `Transfer`, `GetOrCreate`), not separate getters and setters that callers must combine safely.

You'll meet the same bug in databases, where two requests both read `stock = 1`. Transactions and `UPDATE ... WHERE stock > 0` solve it there (Lesson 43).

## **5. What `go vet` finds for free**

This code has two mistakes:

```go
type Counter struct {
	mu sync.Mutex
	n  int
}

func (c Counter) Inc() { // value receiver: locks a COPY
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

var c Counter
var wg sync.WaitGroup
for range 10 {
	go func() {
		wg.Add(1) // too late: Wait may already have returned
		defer wg.Done()
		c.Inc()
	}()
}
wg.Wait()
```

```
main.go:13:9: Inc passes lock by value: example.com/bugs.Counter contains sync.Mutex
main.go:24:10: WaitGroup.Add called from inside new goroutine
```

Use a pointer receiver, and use `wg.Go`, which makes the second mistake impossible. `go vet` takes seconds, so run it before every commit.

## **6. Review checklist**

For every `go` statement:

1. **How does it end?** Name the event: channel closed, `ctx` cancelled, work finished
2. **Who waits for it?** A WaitGroup, `errgroup` or channel
3. **What if it panics?** A panic in any goroutine kills the whole program (Lesson 27)

For every channel:

4. **Who closes it**, and have all senders finished by then?
5. **What if the receiver stops early?**

For every shared variable:

6. **What protects it**, and is that used for **every** access, including reads?
7. **Is there a check followed by an action** with the lock released in between?
8. **Is anything slow** done while holding the lock?

And always:

```
go vet ./...
go test -race ./...
```

The strongest protection is **less concurrency**. Keep functions synchronous and let the **caller** add `go`. In the capstone, only one function starts goroutines.

## **7. Phase 4 Capstone — URL health checker**

Build a command that checks many URLs at once and tells you which ones are down.

### **Requirements**

1. **Input:** URLs as arguments, or one per line on **stdin** (skip empty lines and `#` comments)
2. **Worker pool** with a `-workers` flag (default 5)
3. **`-timeout`** per URL (default 2s) and **`-total`** for the whole run (default 30s), both using `context`
4. **Results are printed as they arrive**, with the time each one took
5. **A summary:** how many are up and down, the kinds of failure (timeout, bad status, failed to connect), the average time and the slowest URL
6. **Ctrl+C** stops at once and still prints the summary of what was finished
7. **A URL that was interrupted is "not checked"**, not "down"
8. **Exit codes:** `0` everything is up, `1` something is down or wasn't checked, `2` wrong usage
9. Bad URLs are all reported at once, **before** anything is checked
10. No goroutine leaks, and nothing reported by `-race`

### **Where each lesson is used**

| Lesson | In the capstone |
| ------ | --------------- |
| 27 Goroutines      | Producer, workers and closer; every one of them has a clear end |
| 28 Synchronization | `wg.Go`; no mutex, because one goroutine owns the summary |
| 29 Channels        | `jobs` and `results`, ownership, `<-chan Result` as the return type |
| 30 `select`        | "Send, or give up" for both channels |
| 31 `context`       | Ctrl+C → total limit → limit per URL; `context.Cause` |
| 32 Patterns        | The worker pool and its left-to-right shutdown |
| Phase 3            | `Doer` interface, `*StatusError` with `errors.As`, `ErrTimeout` with `errors.Is`, `errors.Join` |
| Phase 2            | `flag`, stdin/stdout/stderr, exit codes |

### **Try it yourself first**

```
mkdir healthcheck && cd healthcheck
go mod init example.com/healthcheck
mkdir -p cmd/healthcheck cmd/demoserver internal/checker
```

Suggested order:

1. Copy `cmd/demoserver` from below. It gives you slow and broken pages without bothering real websites
2. `check` for **one** URL, with a timeout. No goroutines yet
3. `Run` with the worker pool
4. The summary
5. `cmd/healthcheck`: flags, input, output and exit codes
6. Ctrl+C and `-total` last. Test them with a very slow URL

### **Reference solution**

**`internal/checker/checker.go`**

```go
// Package checker checks many URLs at once with a fixed number of workers.
package checker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

var ErrTimeout = errors.New("timeout")

// StatusError means the server answered, but with a 4xx or 5xx status.
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("status %d %s", e.Code, http.StatusText(e.Code))
}

// Result is the outcome for one URL. Err is nil if the URL is up.
type Result struct {
	URL  string
	Took time.Duration
	Err  error
}

// Doer is the one method we need from *http.Client.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

type Checker struct {
	client  Doer
	workers int
	timeout time.Duration // per URL
}

func New(client Doer, workers int, timeout time.Duration) *Checker {
	return &Checker{client: client, workers: workers, timeout: timeout}
}

// Run checks every URL and sends each result as soon as it's ready. The
// channel closes when all URLs are checked, or soon after ctx is cancelled.
// After a cancellation, unfinished URLs have no result.
func (c *Checker) Run(ctx context.Context, urls []string) <-chan Result {
	jobs := make(chan string)
	results := make(chan Result)

	go func() { // producer: owns jobs
		defer close(jobs)
		for _, u := range urls {
			select {
			case jobs <- u:
			case <-ctx.Done():
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for range min(c.workers, len(urls)) {
		wg.Go(func() {
			for u := range jobs {
				r := c.check(ctx, u)
				if ctx.Err() != nil {
					return // interrupted: this says nothing about the URL
				}
				select {
				case results <- r:
				case <-ctx.Done():
					return
				}
			}
		})
	}

	go func() { // closer: owns closing results
		wg.Wait()
		close(results)
	}()
	return results
}

// check is its own function so that defer runs once per URL.
func (c *Checker) check(ctx context.Context, url string) Result {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	start := time.Now()
	err := c.get(ctx, url)
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("%w after %v", ErrTimeout, c.timeout)
	}
	return Result{URL: url, Took: time.Since(start), Err: err}
}

func (c *Checker) get(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// Read a little of the body so that the connection can be reused.
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)); err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return &StatusError{Code: resp.StatusCode}
	}
	return nil
}
```

**`internal/checker/summary.go`**

```go
package checker

import (
	"errors"
	"time"
)

// Summary is filled by ONE goroutine calling Add, so it needs no mutex.
type Summary struct {
	Total     int // URLs we were asked to check
	Up        int
	Timeouts  int
	BadStatus int
	Failed    int // no connection, unknown host, ...
	Slowest   Result
	upTime    time.Duration
}

func (s *Summary) Add(r Result) {
	var statusErr *StatusError
	switch {
	case r.Err == nil:
		s.Up++
		s.upTime += r.Took
		if r.Took > s.Slowest.Took {
			s.Slowest = r
		}
	case errors.Is(r.Err, ErrTimeout):
		s.Timeouts++
	case errors.As(r.Err, &statusErr):
		s.BadStatus++
	default:
		s.Failed++
	}
}

func (s *Summary) Down() int { return s.Timeouts + s.BadStatus + s.Failed }

// NotChecked is above 0 only when the run was cancelled.
func (s *Summary) NotChecked() int { return s.Total - s.Up - s.Down() }

// Average is the average time of the URLs that are up.
func (s *Summary) Average() time.Duration {
	if s.Up == 0 {
		return 0
	}
	return s.upTime / time.Duration(s.Up)
}
```

**`cmd/healthcheck/main.go`**

```go
// Command healthcheck checks many URLs at once.
//
//	healthcheck [flags] url...
//	healthcheck [flags] < urls.txt
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"example.com/healthcheck/internal/checker"
)

const (
	exitOK    = 0 // every URL is up
	exitDown  = 1 // something is down or wasn't checked
	exitUsage = 2
)

var errRunTimeout = errors.New("total time limit reached")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workers := fs.Int("workers", 5, "how many URLs to check at once")
	timeout := fs.Duration("timeout", 2*time.Second, "time limit per URL")
	total := fs.Duration("total", 30*time.Second, "time limit for the whole run")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if *workers < 1 || *timeout <= 0 || *total <= 0 {
		fmt.Fprintln(stderr, "error: -workers, -timeout and -total must be above 0")
		return exitUsage
	}

	urls := fs.Args()
	if len(urls) == 0 {
		var err error
		if urls, err = readURLs(stdin); err != nil {
			fmt.Fprintln(stderr, "error: reading URLs:", err)
			return exitUsage
		}
	}
	if err := validate(urls); err != nil {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}

	ctx, cancel := context.WithTimeoutCause(ctx, *total, errRunTimeout)
	defer cancel()

	start := time.Now()
	summary := checker.Summary{Total: len(urls)}
	for r := range checker.New(&http.Client{}, *workers, *timeout).Run(ctx, urls) {
		summary.Add(r)
		if r.Err != nil {
			fmt.Fprintf(stdout, "DOWN  %6s  %s  (%v)\n", ms(r.Took), r.URL, r.Err)
		} else {
			fmt.Fprintf(stdout, "UP    %6s  %s\n", ms(r.Took), r.URL)
		}
	}

	printSummary(stdout, &summary, time.Since(start))
	if summary.NotChecked() > 0 {
		fmt.Fprintf(stderr, "stopped early: %v\n", context.Cause(ctx))
	}
	if summary.Up < summary.Total {
		return exitDown
	}
	return exitOK
}

func printSummary(w io.Writer, s *checker.Summary, took time.Duration) {
	fmt.Fprintf(w, "\n%d URLs in %s: %d up, %d down", s.Total, ms(took), s.Up, s.Down())
	if n := s.NotChecked(); n > 0 {
		fmt.Fprintf(w, ", %d not checked", n)
	}
	fmt.Fprintln(w)
	if s.Down() > 0 {
		fmt.Fprintf(w, "down:    %d timeout, %d bad status, %d failed\n", s.Timeouts, s.BadStatus, s.Failed)
	}
	if s.Up > 0 {
		fmt.Fprintf(w, "average: %s, slowest: %s (%s)\n", ms(s.Average()), s.Slowest.URL, ms(s.Slowest.Took))
	}
}

func ms(d time.Duration) string { return fmt.Sprintf("%dms", d.Milliseconds()) }

// readURLs reads one URL per line, skipping empty lines and # comments.
func readURLs(r io.Reader) ([]string, error) {
	var urls []string
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		urls = append(urls, line)
	}
	return urls, scanner.Err()
}

// validate reports ALL bad URLs at once.
func validate(urls []string) error {
	if len(urls) == 0 {
		return errors.New("error: no URLs given")
	}
	var errs []error
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("error: not an http(s) URL: %q", raw))
		}
	}
	return errors.Join(errs...)
}
```

**`cmd/demoserver/main.go`**

```go
// Command demoserver is a local server with good, slow and broken pages.
package main

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

func main() {
	mux := http.NewServeMux()

	// /wait/300ms answers after 300ms
	mux.HandleFunc("GET /wait/{duration}", func(w http.ResponseWriter, r *http.Request) {
		d, err := time.ParseDuration(r.PathValue("duration"))
		if err != nil {
			http.Error(w, "bad duration", http.StatusBadRequest)
			return
		}
		select {
		case <-time.After(d):
			fmt.Fprintln(w, "ok")
		case <-r.Context().Done():
			log.Println("client gave up on", r.URL.Path)
		}
	})

	// /status/503 answers with status 503
	mux.HandleFunc("GET /status/{code}", func(w http.ResponseWriter, r *http.Request) {
		code, err := strconv.Atoi(r.PathValue("code"))
		if err != nil || code < 200 || code > 599 {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		w.WriteHeader(code)
	})

	log.Println("demo server on http://localhost:8099")
	log.Fatal(http.ListenAndServe("localhost:8099", mux))
}
```

**`urls.txt`**

```
# good pages
http://localhost:8099/wait/50ms
http://localhost:8099/wait/120ms
http://localhost:8099/wait/200ms
http://localhost:8099/wait/300ms

# problems
http://localhost:8099/wait/5s
http://localhost:8099/status/404
http://localhost:8099/status/503
http://localhost:1/nothing-listens-here
```

### **Build and run**

Start the demo server in one terminal:

```
go run ./cmd/demoserver
```

Then in another:

```
go build -race -o hc ./cmd/healthcheck
./hc -workers 3 -timeout 1s < urls.txt
echo $?
```

```
UP      51ms  http://localhost:8099/wait/50ms
UP     121ms  http://localhost:8099/wait/120ms
UP     201ms  http://localhost:8099/wait/200ms
DOWN     0ms  http://localhost:8099/status/404  (status 404 Not Found)
DOWN     0ms  http://localhost:8099/status/503  (status 503 Service Unavailable)
DOWN     0ms  http://localhost:1/nothing-listens-here  (Get "http://localhost:1/nothing-listens-here": dial tcp [::1]:1: connect: connection refused)
UP     301ms  http://localhost:8099/wait/300ms
DOWN  1000ms  http://localhost:8099/wait/5s  (timeout after 1s)

8 URLs in 1123ms: 4 up, 4 down
down:    1 timeout, 2 bad status, 1 failed
average: 169ms, slowest: http://localhost:8099/wait/300ms (301ms)
1
```

(Times and order vary a little from run to run. On your computer the connection error may show `127.0.0.1` instead of `[::1]`.)

One at a time this would take about 1.7 seconds. With three workers it takes 1.1, most of which is spent waiting for the page that times out.

**A limit for the whole run:**

```
./hc -workers 2 -timeout 10s -total 400ms < urls.txt
```

```
UP      52ms  http://localhost:8099/wait/50ms
UP     121ms  http://localhost:8099/wait/120ms
UP     200ms  http://localhost:8099/wait/200ms

8 URLs in 400ms: 3 up, 0 down, 5 not checked
average: 125ms, slowest: http://localhost:8099/wait/200ms (200ms)
stopped early: total time limit reached
```

**Ctrl+C** after half a second, with `./hc -timeout 10s < urls.txt`, ends like this:

```
8 URLs in 494ms: 4 up, 3 down, 1 not checked
down:    0 timeout, 2 bad status, 1 failed
average: 169ms, slowest: http://localhost:8099/wait/300ms (301ms)
stopped early: interrupt signal received
```

(With a Go 1.25 toolchain the last line says `context canceled`.)

**Wrong input:**

```
./hc nope ftp://x
```

```
error: not an http(s) URL: "nope"
error: not an http(s) URL: "ftp://x"
```

Look at the demo server's terminal too. It prints `client gave up on /wait/5s`: the timeout stopped the work on the server as well.

Put flags **before** the URLs. The `flag` package stops looking for flags at the first argument that isn't one (Lesson 19).

### **Design notes — read these**

- **`check` is a separate function** so that `defer cancel()` runs after each URL. Inside the worker's loop, the defers would pile up until the worker ends
- **How do we tell "this URL is slow" from "the whole run was stopped"?** Both can give `DeadlineExceeded`. After `check`, the worker looks at the **outer** `ctx`. If that has ended, the result is thrown away
- **`NotChecked` is calculated** as total − up − down. Nothing has to record what was interrupted, so it can't be recorded wrongly
- **`Run` is the only function with `go` in it.** `check`, `get` and `Add` are ordinary code, which makes them easy to test
- **The caller just ranges over a channel.** It doesn't know there are workers
- **`defer resp.Body.Close()`** is required. Without it, connections and their goroutines leak
- **`main` calls `stop()` and then `os.Exit`**, not `defer stop()`, because `os.Exit` skips defers (Lesson 24)

## **8. Practice exercises**

### **Exercise 1 — Name the bug**

For each one, say whether it's a deadlock, a leak, a data race or a race condition. Then run it to check, and fix it.

```go
// A
var mu sync.Mutex
mu.Lock()
if true {
	mu.Lock()
	fmt.Println("hello")
	mu.Unlock()
}
mu.Unlock()

// B
var names []string
var wg sync.WaitGroup
for i := range 100 {
	wg.Go(func() { names = append(names, fmt.Sprint(i)) })
}
wg.Wait()
fmt.Println(len(names))

// C
func firstOf(urls []string) string {
	ch := make(chan string)
	for _, u := range urls {
		go func() { ch <- download(u) }()
	}
	return <-ch
}
```

### **Exercise 2 — Read a goroutine dump**

Run Section 1's transfer, but add `go func() { for { time.Sleep(time.Second) } }()` at the start of `main`. What happens to the deadlock message? Press Ctrl+\\ and find the two stuck goroutines in the output.

### **Exercise 3 — A safe cache**

Write a `Cache` with `GetOrLoad(key string, load func() (string, error)) (string, error)`. Call it from 100 goroutines with the same key and count how often `load` runs. Make it run **once**, **without** holding the lock while loading a **different** key. (Hint: one `sync.Once` or channel per key.)

### **Exercise 4 — Break the capstone**

Make each change on its own, predict the result, then run it with `-race`:

1. Remove `defer close(jobs)`
2. Move `wg.Wait(); close(results)` out of its goroutine, so that it runs before `return results`
3. Replace the worker's `select` with `results <- r`, and stop reading after the first result
4. Call `summary.Add` inside the workers

### **Exercise 5 — Leak detector**

Write `checkLeaks(fn func()) int`. It counts the goroutines, runs `fn`, waits up to 1 second for the count to return to what it was, and returns how many are left. Use it on Section 2's `search`, and on your fixed version.

### **Bonus — Extend the health checker**

1. `-retries 2`: try again after a timeout or a 5xx status, but not after a 404. Wait a little longer before each retry, and stop waiting when `ctx` is cancelled
2. `-every 30s`: repeat the check until Ctrl+C, and print only **changes** (up → down, down → up)
3. `-json`: print the results as JSON (Lesson 14)
4. Allow at most 2 checks at a time to the **same host**, whatever `-workers` says

## **Phase 4 — Completion**

**Concurrency**

# **7/7 Completed**

- 27\. Goroutines ✅
- 28\. Synchronization ✅
- 29\. Channels ✅
- 30\. `select` ✅
- 31\. `context` ✅
- 32\. Concurrency Patterns ✅
- 33\. Concurrency Bugs + Capstone ✅

Next — **Phase 5: HTTP / REST API**, starting with **Lesson 34: HTTP Fundamentals & `http.Client`**. You've already used the client in this capstone. Phase 5 explains what's happening underneath, then moves to the other side: writing your own server, where every request runs in its own goroutine and everything from this phase applies.
