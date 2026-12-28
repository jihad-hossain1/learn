# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 24: Defer, Panic & Recover**

Phase 3

Lesson 24 of 26 (Phase 3: 5 of 7)

Intermediate

You've used `defer file.Close()` since Lesson 15. This lesson shows exactly how `defer` works, because a few details (argument timing, changing return values) are behind both clever patterns and subtle bugs.

Then the other side of Go's error story. Lesson 23 was about **errors**: expected problems, returned as values. This lesson is about **panics**: the program hitting something that should never happen. You'll see what a panic does, when (rarely) to cause one yourself, and how `recover` stops one bad request or job from crashing a whole server.

TypeScript / Node.js comparison:

| TypeScript / Node.js                           | Go                                       |
| ---------------------------------------------- | ---------------------------------------- |
| `try { ... } finally { cleanup() }`            | `defer cleanup()`                        |
| `throw` for **any** failure                    | `return err` for expected failures; `panic` only for bugs |
| An uncaught exception crashes the process      | An unrecovered panic crashes the program (exit code 2) |
| `catch (e)` around anything                    | `recover()`, only inside a deferred function |
| `process.on("uncaughtException")`              | No equivalent: a panic in another goroutine can't be caught from outside |
| Express error middleware catches throws        | Recovery middleware with `recover` (Phase 5) |

### **What you'll learn**

- `defer`: when it runs, in what order, and when its arguments are evaluated
- Changing return values from a deferred function
- Useful patterns: cleanup, wrapping errors, timing, checking `Close`
- Traps: `defer` in loops, `os.Exit`
- What a panic is, and the runtime panics you'll meet
- When panicking is acceptable: `Must` functions and impossible states
- `recover`: turning a panic into an error
- The rules: `recover` works only in a deferred function, and only in the same goroutine

## **1. `defer` basics**

`defer` schedules a function call to run **when the surrounding function returns**, whichever way it returns.

```go
func earlyReturn(fail bool) string {
	defer fmt.Println("  cleanup runs on every path")
	if fail {
		return "failed early"
	}
	return "finished"
}

fmt.Println(earlyReturn(true))
fmt.Println(earlyReturn(false))
```

```
  cleanup runs on every path
failed early
  cleanup runs on every path
finished
```

That's why you write `defer f.Close()` **right after** opening the file: however many `return` statements follow, it can't be forgotten. Cleanup sits next to the thing it cleans up.

### **Order: last in, first out (LIFO)**

```go
func order() {
	fmt.Println("start")
	defer fmt.Println("deferred 1")
	defer fmt.Println("deferred 2")
	defer fmt.Println("deferred 3")
	fmt.Println("end")
}
```

```
start
end
deferred 3
deferred 2
deferred 1
```

Deferred calls form a **stack**: the last one deferred runs first. That's the order you want: if you open a database, then a transaction, then a file, they close as file, then transaction, then database. Things that depend on others close first.

## **2. When are the arguments evaluated?**

This is the most important `defer` detail:

```go
func argsEval() {
	x := 1
	defer fmt.Println("defer with argument:", x)             // x is read NOW (1)
	defer func() { fmt.Println("defer with closure:", x) }() // x is read LATER
	x = 2
	fmt.Println("x is now", x)
}
```

```
x is now 2
defer with closure: 2
defer with argument: 1
```

- **Arguments** of a deferred call are evaluated **immediately**, at the `defer` line. `fmt.Println` was given the value `1` right then
- A **closure** reads variables when it **runs** (Lesson 17: closures capture variables, not values), so it sees `2`

The same applies to the **receiver** of a method:

```go
type Logger struct{ prefix string }

func (l Logger) Close() { fmt.Println(l.prefix, "closed") }

l := Logger{"[A]"}
defer l.Close() // copies l NOW (value receiver)
l.prefix = "[B]"
// prints: [A] closed
```

**Rule:** if a deferred call must see the **final** value of a variable, wrap it in `defer func() { ... }()`.

## **3. Changing return values: named results**

A deferred closure runs **after** the `return` statement has set the result values, but **before** the caller receives them. If the results have **names** (Lesson 6), the closure can change them:

```go
func double() (result int) {
	defer func() { result *= 2 }()
	return 21 // sets result = 21, then the defer doubles it
}

fmt.Println(double()) // 42
```

That looks like a party trick, but it enables two real patterns.

### **Pattern A: add context to every error in one place**

```go
func loadConfig(path string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("load config %s: %w", path, err)
		}
	}()

	if path == "" {
		return errors.New("empty path")
	}
	// ... many more returns, all wrapped automatically ...
	return nil
}

fmt.Println(loadConfig(""))         // load config : empty path
fmt.Println(loadConfig("app.json")) // <nil>
```

### **Pattern B: don't lose the error from `Close`**

Lesson 22: when **writing** a file, `Close` can fail. A plain `defer f.Close()` throws that error away. Catch it in the named result:

```go
func writeFile(path, text string) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			err = errors.Join(err, cerr) // keep both errors if both happened
		}
	}()

	_, err = f.WriteString(text)
	return err
}
```

For files you only **read**, plain `defer f.Close()` is fine.

## **4. `defer` for timing and tracing**

A function that **returns** a function makes a neat one-line timer:

```go
func timer(name string) func() {
	start := time.Now()
	fmt.Println("→ enter", name)
	return func() {
		fmt.Printf("← exit %s (%v)\n", name, time.Since(start).Round(time.Millisecond))
	}
}

func slowWork() {
	defer timer("slowWork")() // note the () at the end
	time.Sleep(25 * time.Millisecond)
}
```

```
→ enter slowWork
← exit slowWork (25ms)
```

Read `defer timer("slowWork")()` using Section 2's rule: `timer("slowWork")` is evaluated **now** (prints "enter", starts the clock), and the function it **returns** is what gets deferred. Forget the last `()` and the timer is created at the end instead, measuring nothing.

Other common deferred pairs you'll write: `mu.Lock()` / `defer mu.Unlock()` (Phase 4), `tx, _ := db.Begin()` / `defer tx.Rollback()` (Phase 6), `resp, _ := http.Get(...)` / `defer resp.Body.Close()` (Phase 5).

## **5. Two `defer` traps**

### **A. `defer` inside a loop**

```go
for i := range 3 {
	defer fmt.Println("loop defer", i)
}
fmt.Println("loop finished")
```

```
loop finished
loop defer 2
loop defer 1
loop defer 0
```

Deferred calls wait for the **function** to end, not the loop iteration. With files, that's a real bug:

```go
for _, path := range thousandsOfPaths {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close() // nothing is closed until the whole function returns!
	// ...
}
```

Every file stays open until the end, and you can run out of file handles (Linux allows about 1024 per process by default). **Fix:** move the loop body into its own function, so each `defer` runs at the end of each call:

```go
for _, path := range thousandsOfPaths {
	if err := processFile(path); err != nil { // processFile has its own defer f.Close()
		return err
	}
}
```

### **B. `os.Exit` skips `defer`**

You saw this in Lesson 19: `os.Exit` ends the program **immediately**, and no deferred calls run. `log.Fatal` calls `os.Exit` too. That's why `main` should be the only place that exits, using the `run()` pattern.

## **6. What is a panic?**

A **panic** means "this program has reached a state it can't continue from". When a panic happens:

1. The current function **stops** immediately
2. Its **deferred** calls run
3. Then its caller stops and runs **its** deferred calls, and so on up the call stack
4. If nothing **recovers**, the program prints the panic value and a **stack trace**, and exits with code **2**

```go
func getPrice(prices []int, i int) int {
	return prices[i]
}

func main() {
	defer fmt.Println("main's defer still runs")
	prices := []int{100, 200, 300}
	fmt.Println(getPrice(prices, 1))
	fmt.Println(getPrice(prices, 5))
	fmt.Println("never printed")
}
```

```
$ go build -o crash . && ./crash
200
main's defer still runs
panic: runtime error: index out of range [5] with length 3

goroutine 1 [running]:
main.getPrice(...)
	/home/you/crash/main.go:6
main.main()
	/home/you/crash/main.go:13 +0xa6
$ echo $?
2
```

Learn to read the stack trace: it lists the call stack **from the panic outwards**. `getPrice` at `main.go:6` panicked, called from `main` at `main.go:13`. The first line of **your** code in the trace is usually where to look.

### **Runtime panics you'll meet**

Most panics are not written by you. The Go runtime panics when your code does something impossible:

| Code                                     | Panic message |
| ---------------------------------------- | ------------- |
| `s[5]` on a 3-element slice              | `runtime error: index out of range [5] with length 3` |
| `m["a"] = 1` on a nil map (Lesson 8)     | `assignment to entry in nil map` |
| `p.field` when `p` is a nil pointer      | `runtime error: invalid memory address or nil pointer dereference` |
| `x.(int)` when `x` holds a string (Lesson 21) | `interface conversion: interface {} is string, not int` |
| `a / b` with integer `b == 0`            | `runtime error: integer divide by zero` |
| `slices.Max` of an empty slice (Lesson 18) | `slices.Max: empty list` |

These are **bugs in the program**, not bad input. The fix is to correct the code: check the length, `make` the map, check for nil, use `v, ok`.

## **7. When should you call `panic` yourself?**

`panic(value)` takes **any** value. Usually a string or an error:

```go
panic("something impossible happened")
panic(fmt.Errorf("invariant broken: %w", os.ErrInvalid))
```

**Almost never.** Lesson 23's rule: anything that can go wrong at runtime (bad input, a missing file, network failure, a declined card) is an **error**. Panic is for:

| Acceptable panic                               | Example |
| ---------------------------------------------- | ------- |
| A programmer mistake that "can't happen"       | A `switch` over an enum hits a value that doesn't exist; an internal function gets a nil argument it documented as required |
| Setup that must succeed before the program starts | Compiling a regex written in your source code; parsing built-in templates |

### **`Must` functions**

The standard library has functions that return an error **and** a panicking `Must` version for values fixed in your source code:

```go
var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[a-z]{2,}$`)

fmt.Println(emailRe.MatchString("rahim@example.com"), emailRe.MatchString("nope")) // true false
```

If the pattern has a typo, the program panics **at startup**, where you see it immediately, not on some rare request a week later:

```
regexp: Compile(`[a-`): error parsing regexp: missing closing ]: `[a-`
```

**Rule:** use `MustCompile` only for patterns written in your code. For a pattern that comes from a user or a config file, use `regexp.Compile` and handle the error.

Never panic in a **library** for an ordinary failure: the caller can't easily handle it, and one bad input would crash their whole server.

## **8. `recover` — stopping a panic**

`recover()` stops a panic and returns the value passed to `panic`. It only works **inside a deferred function**, because deferred functions are the only code that runs while a panic is unwinding the stack.

```go
func safeDivide(a, b int) (result int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("recovered: %v", r) // turn the panic into an error
		}
	}()
	return a / b, nil
}

fmt.Println(safeDivide(10, 2)) // 5 <nil>
fmt.Println(safeDivide(10, 0)) // 0 recovered: runtime error: integer divide by zero
```

How it fits together:

1. `a / b` panics
2. The deferred function runs; `recover()` returns the panic value and **stops the panic**
3. The deferred function sets the **named result** `err` (Section 3)
4. `safeDivide` returns normally to its caller, with `err` set

If there was no panic, `recover()` returns `nil`, so the `if` does nothing.

### **Rule 1: `recover` must be called directly by the deferred function**

```go
func helperRecover() {
	if r := recover(); r != nil { // ← does NOT work here
		fmt.Println("helper recovered", r)
	}
}

func indirect() {
	defer func() {
		helperRecover() // called from the deferred function, not deferred itself
	}()
	panic("deep")
}
```

Calling `indirect()` still panics: `"helper recovered"` is never printed. `recover` only stops a panic when it's called **by the deferred function itself**. (`defer helperRecover()` would work, because then `helperRecover` *is* the deferred function.)

### **Rule 2: `recover` only catches panics in the same goroutine**

Goroutines (Phase 4) are separate threads of execution. A panic in a goroutine can only be recovered **inside that goroutine**. If it isn't, the **whole program** crashes, whatever `recover` you have in `main`. Every goroutine that might panic needs its own `defer`/`recover`. You'll see this again in Phase 4.

### **Where `recover` belongs**

Use `recover` at **boundaries**, where one unit of work must not kill everything else:

- An **HTTP server**: one request hits a bug and panics. Recover, log it, return `500`, and keep serving other users. Go's `net/http` server already does a basic version of this for each request, and in Phase 5 you'll write your own recovery middleware
- A **job runner / worker**: one job panics, the others continue (the project below)

Don't use `recover` as `try/catch` for normal error handling. If you expect it, return an error.

### **Inspect what was recovered**

`recover()` returns `any`, so use Lesson 21's tools:

- `r.(error)`: was an error passed to `panic`? Then you can wrap it with `%w` and use `errors.Is` / `As`
- `r.(runtime.Error)`: was it a runtime panic (index, nil map, nil pointer, ...)? `runtime.Error` is an interface in the `runtime` package
- `debug.Stack()` (package `runtime/debug`) returns the stack trace as bytes, to **log** where the panic happened

## **9. Practical project — A job runner that survives panics**

A nightly batch runs several jobs. Each gets its own temporary folder. Some jobs have bugs. The runner must:

- run **every** job, even if one panics
- turn panics into normal errors, recording **where** they happened
- **always** delete each job's temporary folder
- keep errors usable with `errors.Is` / `errors.As`, even errors that arrived through `panic`

```go
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

// ===== Jobs =====

// A Job does some work inside its own temporary folder.
type Job struct {
	Name string
	Run  func(workDir string) error
}

type Status string

const (
	StatusOK       Status = "ok"
	StatusFailed   Status = "failed"
	StatusPanicked Status = "PANIC"
)

type Result struct {
	Job    string
	Status Status
	Err    error
	Where  string // file:line of the panic, if any
}

// PanicError turns a recovered panic value into a normal error.
type PanicError struct {
	Value any
}

func (e *PanicError) Error() string { return fmt.Sprintf("panic: %v", e.Value) }

// Unwrap lets errors.Is/As see an error that was passed to panic().
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// ===== The runner: defer + recover keep one bad job from stopping the rest =====

func runJob(job Job) (res Result) {
	res.Job = job.Name

	// Deferred calls run in reverse order: 2 runs first, then 1.

	// 1. Always delete the job's temporary folder, even after a panic (runs LAST).
	workDir, err := os.MkdirTemp("", "job-*")
	if err != nil {
		return Result{Job: job.Name, Status: StatusFailed, Err: err}
	}
	defer os.RemoveAll(workDir)

	// 2. Turn a panic into a result (runs FIRST, while the panic is happening).
	//    It changes the named result res, so runJob returns normally.
	defer func() {
		if r := recover(); r != nil {
			res.Status = StatusPanicked
			res.Err = &PanicError{Value: r}
			res.Where = panicLocation(string(debug.Stack()))
		}
	}()

	if err := job.Run(workDir); err != nil {
		return Result{Job: job.Name, Status: StatusFailed, Err: err}
	}
	return Result{Job: job.Name, Status: StatusOK}
}

// panicLocation finds the first line of OUR code after the panic in a stack trace.
func panicLocation(stack string) string {
	afterPanic := false
	for _, line := range strings.Split(stack, "\n") {
		if strings.HasPrefix(line, "panic(") {
			afterPanic = true
			continue
		}
		if afterPanic && strings.HasPrefix(line, "\t") && !strings.Contains(line, "/runtime/") {
			path := strings.Fields(strings.TrimSpace(line))[0] // "/full/path/main.go:42"
			return filepath.Base(path)
		}
	}
	return "unknown"
}

// ===== Example jobs (some with bugs on purpose) =====

var ErrUpstream = errors.New("upstream service unavailable")

type ConfigError struct{ Key string }

func (e *ConfigError) Error() string { return "missing config key " + strconv.Quote(e.Key) }

func importCSV(workDir string) error {
	lines := []string{"LAP-1,Laptop,75000", "MOU-1,Mouse", "KEY-1,Keyboard,2500"}
	for _, line := range lines {
		fields := strings.Split(line, ",")
		price := fields[2] // BUG: the second line has only 2 fields
		_ = price
	}
	return nil
}

func buildReport(workDir string) error {
	path := filepath.Join(workDir, "report.txt")
	return os.WriteFile(path, []byte("daily sales: 128 orders\n"), 0o644)
}

func syncPrices(workDir string) error {
	return fmt.Errorf("sync prices: %w", ErrUpstream) // an expected failure: a normal error
}

func applyDiscounts(workDir string) error {
	var discounts map[string]int // BUG: never created with make
	discounts["LAP-1"] = 10
	return nil
}

func loadSettings(workDir string) error {
	settings := map[string]string{"currency": "BDT"}
	if _, ok := settings["tax_rate"]; !ok {
		// A programmer mistake in a built-in setting: panic with an error value.
		panic(&ConfigError{Key: "tax_rate"})
	}
	return nil
}

func main() {
	jobs := []Job{
		{"import-csv", importCSV},
		{"build-report", buildReport},
		{"sync-prices", syncPrices},
		{"apply-discounts", applyDiscounts},
		{"load-settings", loadSettings},
	}

	var results []Result
	for _, job := range jobs {
		results = append(results, runJob(job))
	}

	fmt.Printf("%-16s %-7s %s\n", "JOB", "STATUS", "DETAILS")
	for _, r := range results {
		detail := ""
		if r.Err != nil {
			detail = r.Err.Error()
		}
		if r.Where != "" {
			detail += " (at " + r.Where + ")"
		}
		fmt.Printf("%-16s %-7s %s\n", r.Job, r.Status, detail)
	}

	// Panics became normal errors, so errors.Is / errors.As work on them.
	fmt.Println()
	for _, r := range results {
		var cfgErr *ConfigError
		switch {
		case errors.Is(r.Err, ErrUpstream):
			fmt.Printf("%s: will retry in 5 minutes\n", r.Job)
		case errors.As(r.Err, &cfgErr):
			fmt.Printf("%s: add %q to the settings file\n", r.Job, cfgErr.Key)
		}
	}

	// Every temporary folder was removed, even for the jobs that panicked.
	leftovers, _ := filepath.Glob(filepath.Join(os.TempDir(), "job-*"))
	fmt.Println("temporary folders left:", len(leftovers))
}
```

### **Run the project**

```
go run .
```

Output:

```
JOB              STATUS  DETAILS
import-csv       PANIC   panic: runtime error: index out of range [2] with length 2 (at main.go:107)
build-report     ok      
sync-prices      failed  sync prices: upstream service unavailable
apply-discounts  PANIC   panic: assignment to entry in nil map (at main.go:124)
load-settings    PANIC   panic: missing config key "tax_rate" (at main.go:132)

sync-prices: will retry in 5 minutes
load-settings: add "tax_rate" to the settings file
temporary folders left: 0
```

### **What did we practice?**

- **Three different outcomes**: `build-report` succeeded, `sync-prices` returned a normal **error** (an expected problem), and three jobs **panicked** (bugs). All five ran
- **Two defers, LIFO order**: the `recover` closure (deferred last) runs **first**, while the panic is still happening; `os.RemoveAll` runs after it. `temporary folders left: 0` proves cleanup happened even for the panicking jobs
- **`recover` + named result**: the deferred closure sets `res.Status`, `res.Err` and `res.Where`, and `runJob` returns normally instead of crashing
- **`PanicError` wraps the panic value** and has an `Unwrap` method (Lesson 23), so the `*ConfigError` passed to `panic` is still found with `errors.As`, and the runner can suggest the fix
- **`debug.Stack()` + `panicLocation`** pinpoint the buggy line (`main.go:107` is `fields[2]`, `main.go:124` is the nil map write). In a real system you'd log the full stack
- The two **runtime panics** are exactly the bugs from Section 6's table: a missing length check, and a map that was never created with `make`
- The panics are **reported, not hidden**: a recovered panic is still a bug to fix. `recover` buys you a clean report and a running system, not correct code

Try this: remove the `defer func() { ... recover() ... }()` block from `runJob` and run again. The first job crashes the whole program with a stack trace, and the other four jobs never run.

## **10. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| `defer` in a loop over files or connections              | Move the body into a function, or close explicitly |
| Expecting a deferred call's **argument** to see later changes | Arguments are evaluated at the `defer` line; use a closure |
| `defer timer("x")` (missing the final `()`)              | `defer timer("x")()` |
| Ignoring `Close` errors on written files                 | Named `err` + deferred closure (Section 3) |
| `os.Exit` / `log.Fatal` deep in the program (skips defers) | Return errors; exit only in `main` |
| `panic` for bad input, missing files, network errors     | Return an `error` |
| `recover()` in a helper called from the deferred function | Call `recover()` directly in the deferred function |
| Expecting `main`'s `recover` to catch a panic in a goroutine | Recover inside each goroutine (Phase 4) |
| Using `recover` to silently ignore bugs                  | Log the panic and stack trace, return an error, fix the bug |
| `regexp.MustCompile(userInput)`                          | `regexp.Compile` + handle the error |

## **11. Practice exercises**

### **Exercise 1 — Predict the output**

Write down what this prints, then run it:

```go
func f() (n int) {
	defer func() { n += 10 }()
	defer fmt.Println("deferred n:", n)
	n = 5
	return n * 2
}

func main() {
	fmt.Println("result:", f())
}
```

Explain each line using Sections 1–3.

### **Exercise 2 — Trace helper**

Write `trace(name string) func()` that prints `→ name` on entry and `← name (12ms)` on exit, **indented by call depth** (use a package-level depth counter that goes up on entry and down on exit). Use it in three functions that call each other, and check the output is properly nested.

### **Exercise 3 — Safe `Must`**

Write `MustParsePrice(s string) Money` for built-in price constants in your code: it calls your `ParseMoney` (Lesson 19) and panics with a clear message on error. Then write a test-like `main` that recovers from a bad constant and prints the message. When is `MustParsePrice` appropriate, and when must you use `ParseMoney`?

### **Exercise 4 — Close errors**

Write a fake writer whose `Close()` returns `errors.New("flush failed")`. Use it in a `save(w io.WriteCloser, data string) (err error)` function with the Section 3 pattern. Check that: (a) a write error alone is returned, (b) a close error alone is returned, (c) both together are returned via `errors.Join`, and `errors.Is` finds each one.

### **Exercise 5 — Find the leak**

This function processes 5000 log files and fails with `too many open files`. Explain why, using Section 5, then fix it **two** ways:

```go
func countErrors(paths []string) (int, error) {
	total := 0
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "ERROR") {
				total++
			}
		}
	}
	return total, nil
}
```

### **Exercise 6 — Recover per item**

Write `processAll(items []string, fn func(string) int) (results map[string]int, failed map[string]error)` that calls `fn` for each item and **recovers per item**, so one bad item doesn't stop the rest. Test it with a function that panics on empty strings and indexes `s[3]`.

### **Bonus — Extend the job runner**

1. Add a `Timeout`-style field: if a job returns an error wrapping `ErrUpstream`, retry it up to 3 times (Lesson 23 Exercise 2's `retry`), but **never** retry a panicked job (why not?)
2. Write each panic's full `debug.Stack()` to `panics/<job>.log` instead of printing only the location
3. Exit with code 0 if all jobs succeeded, 1 if any failed, and 2 if any panicked, using the `run()` pattern from Lesson 19

## **Phase 3 progress**

**Interfaces, Error Handling & Generics**

# **5/7**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches ✅
- 22\. Standard Interfaces: `io.Reader` / `io.Writer` ✅
- 23\. Errors as Values ✅
- 24\. Defer, Panic & Recover ✅
- 25\. Generics
- 26\. Interface Design + Phase 3 capstone

Next lesson — **Lesson 25: Generics**: write one function or data structure that works for many types, with full type safety. Type parameters, constraints, `comparable`, `cmp.Ordered`, `~T`, generic types like `Stack[T]` and `Cache[K, V]`, and when **not** to use generics.
