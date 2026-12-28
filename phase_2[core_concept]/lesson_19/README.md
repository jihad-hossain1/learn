# **Phase 2 — Go Core Concepts**

## **Lesson 19: Building CLI Tools + Phase 2 Capstone**

Phase 2

Lesson 19 of 19

Intermediate

Go is one of the best languages for command-line tools. `docker`, `kubectl`, `terraform`, `gh` and `hugo` are all written in Go. The reason: `go build` gives you **one file** that runs without installing Go, Node or anything else.

In this lesson you'll learn how a CLI program talks to the outside world, then build the **Phase 2 capstone**: an inventory manager that uses everything from Lessons 11–18.

Node.js comparison:

| Node.js                                  | Go                                  |
| ---------------------------------------- | ----------------------------------- |
| `process.argv.slice(2)`                  | `os.Args[1:]`                       |
| `commander` / `yargs` package            | `flag` package (standard library)   |
| `process.exit(1)`                        | `os.Exit(1)`                        |
| `console.error(...)`                     | `fmt.Fprintln(os.Stderr, ...)`      |
| `process.env.PORT ?? "3000"`             | `cmp.Or(os.Getenv("PORT"), "3000")` |
| `"bin"` in package.json + `npm link`     | `go build` / `go install`           |

### **What you'll learn**

- The 5 ways a CLI program talks to the world: arguments, flags, stdin, stdout/stderr, exit codes
- `os.Args`
- Exit codes, and why `defer` does not run after `os.Exit`
- stdout vs stderr
- The `flag` package: typed flags, custom flags with `flag.Func`, usage text
- Subcommands with `flag.NewFlagSet` (like `git add`, `git commit`)
- Reading piped input from stdin
- Aligned tables with `text/tabwriter`
- Config order: flag → environment variable → default
- The `run()` pattern that keeps `main` tiny

## **1. How a CLI program talks to the world**

```
                  arguments + flags          environment variables
   inv -file x.json list -sort price            INV_FILE=...
                │                                     │
                ▼                                     ▼
 stdin ───▶ ┌──────────────────────────────────────────────┐ ───▶ stdout (results)
 (pipes)    │                your program                  │ ───▶ stderr (errors, help)
            └──────────────────────────────────────────────┘ ───▶ exit code (0 = OK)
```

A good CLI tool:

- writes **results** to stdout and **errors/messages** to stderr
- returns exit code **0** on success and **non-zero** on failure
- prints help with `-h`
- works in pipes: `inv export | grep furniture`

## **2. Command-line arguments: `os.Args`**

```go
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Println("program:", os.Args[0])
	fmt.Println("arguments:", os.Args[1:])
	fmt.Println("count:", len(os.Args)-1)
}
```

Build it, then run it with arguments:

```
go build -o app .
./app add Laptop 75000 "Gaming Mouse"
```

```
program: ./app
arguments: [add Laptop 75000 Gaming Mouse]
count: 4
```

- `os.Args[0]` is the program itself; your arguments start at index 1
- Every argument is a **string**, even `75000`. Convert with `strconv` (Lesson 13)
- Quotes are handled by the shell: `"Gaming Mouse"` arrives as **one** argument

You can also pass arguments to `go run`: `go run . add Laptop 75000`. Building once with `go build` is faster when you test many times.

Reading `os.Args` by hand is fine for one or two arguments. For anything more, use the `flag` package (Section 5).

## **3. Exit codes**

Every program ends with a number. `0` means success; anything else means failure. Shells, scripts, CI pipelines and Docker all check it.

| Code | Common meaning                                     |
| ---- | -------------------------------------------------- |
| `0`  | Success                                            |
| `1`  | General error (file not found, invalid data, ...)  |
| `2`  | Wrong usage (missing argument, unknown flag)       |

`os.Exit(n)` ends the program immediately with code `n`:

```go
func main() {
	defer fmt.Println("cleanup (deferred)")

	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "error: missing name")
		fmt.Fprintln(os.Stderr, "usage: greet NAME")
		os.Exit(2)
	}
	fmt.Println("Hello,", os.Args[1])
}
```

```
$ ./greet Rahim
Hello, Rahim
cleanup (deferred)
$ echo $?
0

$ ./greet
error: missing name
usage: greet NAME
$ echo $?
2
```

`echo $?` prints the exit code of the last command.

**Notice:** with `os.Exit(2)`, `cleanup (deferred)` was **not** printed. `os.Exit` stops the program right away and **skips every `defer`**. In Lesson 15 you used `defer file.Close()`. If you call `os.Exit` after that, the file is never closed properly.

That's why real Go programs call `os.Exit` in exactly **one** place, at the end of `main` (see Section 10).

## **4. stdout vs stderr**

There are two output streams:

| Stream   | Write with                       | Use for |
| -------- | -------------------------------- | ------- |
| stdout   | `fmt.Println(...)`               | The **result**: the data the user asked for |
| stderr   | `fmt.Fprintln(os.Stderr, ...)`   | Errors, warnings, progress, help |

Why does it matter? Because of pipes and redirects:

```
./greet 2>/dev/null       # hide errors (stderr goes to "nowhere")
./inv export > out.csv    # only stdout goes to the file
```

If you printed errors to stdout, they would end up **inside** `out.csv` and break it.

`fmt.Fprintln`, `fmt.Fprintf` and `fmt.Fprint` work like `Println`/`Printf`/`Print`, but take a destination first. `os.Stdout`, `os.Stderr`, an open file, and a `strings.Builder` can all be destinations, because they are all `io.Writer`s. You'll learn what that means in Phase 3.

## **5. The `flag` package**

### **A. Basic flags**

```go
package main

import (
	"flag"
	"fmt"
	"strings"
	"time"
)

func main() {
	name := flag.String("name", "guest", "who to greet")
	count := flag.Int("count", 1, "how many times")
	shout := flag.Bool("shout", false, "print in upper case")
	timeout := flag.Duration("timeout", 2*time.Second, "how long to wait")

	flag.Parse() // reads os.Args[1:] and fills the variables

	msg := "Hello, " + *name
	if *shout {
		msg = strings.ToUpper(msg)
	}
	for range *count {
		fmt.Println(msg)
	}
	fmt.Println("timeout:", *timeout)
	fmt.Println("extra args:", flag.Args())
}
```

Each `flag.X(name, default, help)` returns a **pointer** (Lesson 9). The value is filled in by `flag.Parse()`, so you read it with `*name`.

```
$ ./greet -name Rahim -count 2 -shout -timeout 500ms extra words
HELLO, RAHIM
HELLO, RAHIM
timeout: 500ms
extra args: [extra words]
```

`flag.Args()` returns what's left after the flags: the **positional arguments**. `flag.NArg()` is how many there are, and `flag.Arg(0)` is the first one.

Wrong types are checked for you:

```
$ ./greet -count abc
invalid value "abc" for flag -count: parse error
Usage of ./greet:
  ...
$ echo $?
2
```

The `flag` package printed the error and the usage, and exited with code `2`.

### **B. Flag syntax rules**

| Written as                            | Works? |
| ------------------------------------- | ------ |
| `-name Rahim`, `-name=Rahim`          | Yes    |
| `--name Rahim`, `--name=Rahim`        | Yes (one or two dashes are the same) |
| `-shout`, `-shout=true`, `-shout=false` | Yes  |
| `-shout false`                        | **No**: `false` becomes a positional argument, and shout is `true` |
| `-n` as short for `-name`             | No, unless you define `-n` too |

**Flags must come before positional arguments.** Parsing stops at the first argument that isn't a flag:

```
$ ./greet --name=Nadia hello -count 3
Hello, Nadia
timeout: 2s
extra args: [hello -count 3]
```

`-count 3` came after `hello`, so it was **not** parsed as a flag. This rule is what makes subcommands work (Section 6).

### **C. Help with `-h`, and custom usage text**

`-h` or `-help` prints all flags with their defaults and exits with code `0`. Replace the text with your own using `flag.Usage`:

```go
flag.Usage = func() {
	fmt.Fprintln(os.Stderr, "Usage: greet [flags] [extra words...]")
	fmt.Fprintln(os.Stderr, "\nFlags:")
	flag.PrintDefaults()
}
```

```
$ ./greet -h
Usage: greet [flags] [extra words...]

Flags:
  -count int
    	how many times (default 1)
  -name string
    	who to greet (default "guest")
  -shout
    	print in upper case
  -timeout duration
    	how long to wait (default 2s)
```

### **D. Custom flags with `flag.Func`**

`flag.Func` runs **your function** on the flag's text. If it returns an error, `flag` reports it like a built-in type error. This is where your Lesson 16 enums plug in:

```go
type Role string

var role Role = "customer"
flag.Func("role", "user role: admin, manager or customer", func(value string) error {
	switch Role(value) {
	case "admin", "manager", "customer":
		role = Role(value)
		return nil
	}
	return fmt.Errorf("must be admin, manager or customer")
})
```

```
$ ./greet -role boss
invalid value "boss" for flag -role: must be admin, manager or customer
```

The function is a **closure** (Lesson 17): it changes the `role` variable outside it.

### **E. `flag.String` vs `flag.StringVar`**

Both exist for every type:

```go
name := flag.String("name", "guest", "...") // returns *string

var name string
flag.StringVar(&name, "name", "guest", "...") // fills your variable
```

`Var` versions are handy for filling fields of a config struct: `flag.IntVar(&cfg.Port, "port", 8080, "...")`.

## **6. Subcommands with `flag.NewFlagSet`**

Tools like `git` have **subcommands**, each with its own flags: `git commit -m "..."`, `git log --oneline`. Go's `flag` package does this with a separate **FlagSet** per command:

```go
func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: todo <add|list> [flags]")
		os.Exit(2)
	}

	switch os.Args[1] {
	case "add":
		addCmd := flag.NewFlagSet("add", flag.ExitOnError)
		priority := addCmd.Int("priority", 3, "1 (high) to 5 (low)")
		addCmd.Parse(os.Args[2:])
		if addCmd.NArg() == 0 {
			fmt.Fprintln(os.Stderr, "usage: todo add [-priority N] TEXT")
			os.Exit(2)
		}
		fmt.Printf("added %q with priority %d\n", addCmd.Arg(0), *priority)

	case "list":
		listCmd := flag.NewFlagSet("list", flag.ExitOnError)
		all := listCmd.Bool("all", false, "include finished tasks")
		listCmd.Parse(os.Args[2:])
		fmt.Println("listing tasks, all =", *all)

	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}
```

```
$ ./todo add -priority 1 "buy milk"
added "buy milk" with priority 1
$ ./todo list -all
listing tasks, all = true
$ ./todo add -prio 2 x
flag provided but not defined: -prio
Usage of add:
  -priority int
    	1 (high) to 5 (low) (default 3)
```

The second argument to `NewFlagSet` decides what happens on a bad flag:

| Mode                    | On error                                      | Use when |
| ----------------------- | --------------------------------------------- | -------- |
| `flag.ExitOnError`      | prints usage and calls `os.Exit(2)`           | small tools |
| `flag.ContinueOnError`  | prints usage and **returns the error** to you | you want to control exit codes, or test the code (the capstone uses this) |

> **When to use a library?** For big tools with many nested commands, shell completion and `--long`/`-s` short flags, the community uses [cobra](https://github.com/spf13/cobra) (used by `kubectl`, `gh`, `hugo`). Learn `flag` first: it covers most tools, and cobra makes more sense once you know what it automates.

## **7. Reading from stdin (pipes)**

Many CLI tools read input from **stdin** so they can sit in a pipeline. This program counts repeated lines and prints a table:

```go
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
)

func main() {
	// Is a person typing, or is data piped in?
	info, _ := os.Stdin.Stat()
	if info.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprintln(os.Stderr, "type lines, then press Ctrl+D to finish")
	}

	counts := map[string]int{}
	var order []string
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if counts[line] == 0 {
			order = append(order, line) // remember first-seen order
		}
		counts[line]++
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "read error:", err)
		os.Exit(1)
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ITEM\tCOUNT")
	for _, item := range order {
		fmt.Fprintf(tw, "%s\t%d\n", item, counts[item])
	}
	tw.Flush()
}
```

`items.txt`:

```
Laptop
Mouse
Laptop

Keyboard
Mouse
Laptop
```

```
$ ./count < items.txt
ITEM      COUNT
Laptop    3
Mouse     2
Keyboard  1

$ cat items.txt | ./count     # same result through a pipe
```

- `bufio.Scanner` on `os.Stdin` works exactly like on a file (Lesson 15): stdin **is** a file
- The `ModeCharDevice` check tells a keyboard (a "character device") apart from a pipe or file, so the hint is only shown to humans, on **stderr**
- Always check `scanner.Err()` after the loop

## **8. Tables with `text/tabwriter`**

You saw it above. `tabwriter` lines up columns separated by `\t`:

```go
tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
//                         output  minwidth tabwidth padding padchar flags
fmt.Fprintln(tw, "ID\tNAME\tPRICE")
fmt.Fprintf(tw, "%d\t%s\t%s\n", 1, "Laptop", "75000.00")
tw.Flush() // nothing is printed until Flush!
```

`tabwriter` waits for all rows to know the widest cell in each column, so **forgetting `Flush()` prints nothing**. `padding 2` puts two spaces between columns.

## **9. Config order: flag → environment variable → default**

Professional tools let users set options in several ways, in this order of priority:

1. A **flag** on the command line (highest, most specific)
2. An **environment variable** (set once per shell, or in Docker/CI)
3. A **built-in default**

With `cmp.Or` (Lesson 18) this is one line. The env var (or the default) becomes the flag's **default**, so an explicit flag still wins:

```go
file := flag.String("file", cmp.Or(os.Getenv("INV_FILE"), "inventory.json"), "data file")
```

```
./inv list                          # uses inventory.json
INV_FILE=shop2.json ./inv list      # uses shop2.json
INV_FILE=shop2.json ./inv -file test.json list   # flag wins: test.json
```

## **10. The `run()` pattern**

Section 3 showed that `os.Exit` skips `defer`. Section 6 used `os.Exit` in many places. Real Go programs avoid both problems by keeping `main` tiny:

```go
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	// the whole program: parse args, do work, print to out, return errors
}
```

Why this is better:

- `os.Exit` is called in **one place**; everything inside `run` returns normally, so every `defer` runs
- `run` takes its arguments and output as **parameters**, not globals. In Phase 7 you'll test it by passing fake arguments and a `strings.Builder` as `out`, with no real terminal needed
- Errors flow up as values; `main` decides the exit code

To use exit code `2` for usage mistakes, mark those errors and check for the mark in `main`:

```go
var errUsage = errors.New("invalid usage")

// somewhere inside run:
return fmt.Errorf("%w: add: -price is required", errUsage)

// in main:
if errors.Is(err, errUsage) {
	os.Exit(2)
}
os.Exit(1)
```

`%w` **wraps** `errUsage` inside a more detailed error, and `errors.Is` finds it again. That's all you need for now; Phase 3 explains error wrapping fully.

## **11. Phase 2 Capstone — `inv`, an inventory CLI**

Time to combine Lessons 11–19 into one real tool.

### **What it does**

```
inv — a small inventory manager

Usage:
  inv [-file PATH] <command> [flags] [arguments]

Commands:
  add      -name NAME -category CAT -price PRICE [-stock N]
  list     [-category CAT] [-low N] [-sort name|price|stock|value] [-desc]
  search   TERM
  stock    ID CHANGE        (e.g. "stock 3 10" or "stock 3 -2")
  remove   ID
  summary
  export   (CSV to stdout)

The data file is -file, else $INV_FILE, else inventory.json.
```

Data is saved in a JSON file between runs.

### **Requirements**

1. Prices are stored as **paisa** in an integer type (`Money`) and entered like `1500.50`
2. Categories are a **string enum**; invalid ones are rejected while parsing flags
3. Product names must be unique (case-insensitive)
4. Stock can never go below 0
5. `list` can filter (category, low stock) and sort by any column, ascending or descending
6. Saving must never leave a half-written file, even if the program crashes
7. Results go to stdout, errors to stderr; exit code `0` OK, `1` failure, `2` wrong usage
8. `export` writes CSV to stdout, so `inv export > products.csv` works

### **Where each lesson is used**

| Lesson | Used for |
| ------ | -------- |
| 11 Strings          | case-insensitive search and duplicate check (`strings.ToLower`, `EqualFold`) |
| 12 Packages         | the program is split into 3 files in one package |
| 13 Standard library | `strconv`, `time`, `os`, `math.Round` |
| 14 JSON             | the data file, with struct tags |
| 15 Files            | load/save, missing file = empty inventory, safe save with rename |
| 16 Custom types     | `ProductID`, `Money`, `Category` enum, `ParseMoney`, `ParseCategory` |
| 17 Closures         | `Filter` function type, filter factories, `flag.Func`, a map of sort functions |
| 18 Slices & maps    | `slices.IndexFunc/Delete/SortFunc`, `cmp.Or` tie-breaker, sorted map keys, safe copies |
| 19 CLI              | subcommands, flags, exit codes, stderr, tabwriter, env var config, `run()` |

### **Try it yourself first**

This is a capstone: you'll learn the most by **building it before reading the solution**. Suggested order:

1. `product.go`: the types (`ProductID`, `Money` + `ParseMoney`, `Category` + `ParseCategory`, `Product`)
2. `store.go`: `Load`, `Save`, `Add`; then a first `main.go` with only `add` and `list`
3. Add `stock`, `remove`, `search`
4. Add `list` flags (filter, sort), then `summary` and `export`
5. Clean up errors and exit codes with the `run()` pattern

Set it up in its own folder:

```
mkdir inventory && cd inventory
go mod init example.com/inventory
```

Compare with the reference solution below when you're done or stuck.

### **Reference solution**

<details>
<summary><b>product.go</b> — types (Lesson 16)</summary>

```go
package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ProductID is a defined type so it can't be mixed up with stock numbers.
type ProductID int

// Money is an amount in paisa (Lesson 16): no float rounding errors.
type Money int64

func (m Money) String() string {
	return fmt.Sprintf("%d.%02d", m/100, m%100)
}

// ParseMoney turns user input like "1500" or "1500.5" into Money.
func ParseMoney(text string) (Money, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("invalid price %q: use a positive number like 1500 or 1500.50", text)
	}
	return Money(math.Round(f * 100)), nil
}

// Category is a string enum (Lesson 16): readable in the JSON file.
type Category string

const (
	CatElectronics Category = "electronics"
	CatFurniture   Category = "furniture"
	CatStationery  Category = "stationery"
	CatOther       Category = "other"
)

var allCategories = []Category{CatElectronics, CatFurniture, CatStationery, CatOther}

func ParseCategory(text string) (Category, error) {
	c := Category(strings.ToLower(strings.TrimSpace(text)))
	for _, valid := range allCategories {
		if c == valid {
			return c, nil
		}
	}
	return "", fmt.Errorf("invalid category %q: use one of %v", text, allCategories)
}

type Product struct {
	ID        ProductID `json:"id"`
	Name      string    `json:"name"`
	Category  Category  `json:"category"`
	Price     Money     `json:"price"`
	Stock     int       `json:"stock"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Value is the total value of this product's stock.
func (p Product) Value() Money {
	return p.Price * Money(p.Stock)
}
```

</details>

<details>
<summary><b>store.go</b> — load, save and change the inventory (Lessons 15, 17, 18)</summary>

```go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// Inventory is everything saved in the JSON file.
type Inventory struct {
	NextID   ProductID `json:"nextId"`
	Products []Product `json:"products"`
}

// Load reads the inventory file. A missing file is not an error:
// it just means we start with an empty inventory.
func Load(path string) (*Inventory, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Inventory{NextID: 1, Products: []Product{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var inv Inventory
	if err := json.Unmarshal(data, &inv); err != nil {
		return nil, fmt.Errorf("file %s is not valid inventory JSON: %w", path, err)
	}
	if inv.Products == nil {
		inv.Products = []Product{}
	}
	return &inv, nil
}

// Save writes to a temporary file first, then renames it over the real file.
// If the program crashes halfway, the old file is still complete.
func (inv *Inventory) Save(path string) error {
	data, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	return os.Rename(tmp, path)
}

func (inv *Inventory) Add(name string, cat Category, price Money, stock int) Product {
	p := Product{
		ID:        inv.NextID,
		Name:      name,
		Category:  cat,
		Price:     price,
		Stock:     stock,
		UpdatedAt: time.Now().UTC().Truncate(time.Second),
	}
	inv.NextID++
	inv.Products = append(inv.Products, p)
	return p
}

func (inv *Inventory) index(id ProductID) int {
	return slices.IndexFunc(inv.Products, func(p Product) bool { return p.ID == id })
}

func (inv *Inventory) AdjustStock(id ProductID, delta int) (Product, error) {
	i := inv.index(id)
	if i < 0 {
		return Product{}, fmt.Errorf("no product with id %d", id)
	}
	p := &inv.Products[i] // pointer into the slice, so we change the stored product
	if p.Stock+delta < 0 {
		return Product{}, fmt.Errorf("only %d of %q in stock, cannot remove %d", p.Stock, p.Name, -delta)
	}
	p.Stock += delta
	p.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	return *p, nil
}

func (inv *Inventory) Remove(id ProductID) (Product, error) {
	i := inv.index(id)
	if i < 0 {
		return Product{}, fmt.Errorf("no product with id %d", id)
	}
	removed := inv.Products[i]
	inv.Products = slices.Delete(inv.Products, i, i+1)
	return removed, nil
}

// Filter is a function type (Lesson 17); each filter is built by a closure below.
type Filter func(Product) bool

func inCategory(c Category) Filter { return func(p Product) bool { return p.Category == c } }
func stockAtMost(n int) Filter     { return func(p Product) bool { return p.Stock <= n } }
func nameContains(term string) Filter {
	term = strings.ToLower(term)
	return func(p Product) bool { return strings.Contains(strings.ToLower(p.Name), term) }
}

// Select returns a NEW slice (Lesson 18): sorting it later never reorders the stored products.
func (inv *Inventory) Select(filters ...Filter) []Product {
	result := make([]Product, 0, len(inv.Products))
next:
	for _, p := range inv.Products {
		for _, keep := range filters {
			if !keep(p) {
				continue next
			}
		}
		result = append(result, p)
	}
	return result
}
```

</details>

<details>
<summary><b>main.go</b> — commands, flags, output (Lesson 19)</summary>

```go
package main

import (
	"cmp"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

const usage = `inv — a small inventory manager

Usage:
  inv [-file PATH] <command> [flags] [arguments]

Commands:
  add      -name NAME -category CAT -price PRICE [-stock N]
  list     [-category CAT] [-low N] [-sort name|price|stock|value] [-desc]
  search   TERM
  stock    ID CHANGE        (e.g. "stock 3 10" or "stock 3 -2")
  remove   ID
  summary
  export   (CSV to stdout)

The data file is -file, else $INV_FILE, else inventory.json.
`

// errUsage marks mistakes in how the command was typed (exit code 2).
var errUsage = errors.New("invalid usage")

func main() {
	err := run(os.Args[1:], os.Stdout)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return // success, or the user asked for -h (help was already printed)
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	if errors.Is(err, errUsage) {
		os.Exit(2)
	}
	os.Exit(1)
}

// run holds the whole program. It returns an error instead of calling
// os.Exit, so deferred calls run and it can be tested (Phase 7).
func run(args []string, out io.Writer) error {
	global := flag.NewFlagSet("inv", flag.ContinueOnError)
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	file := global.String("file", cmp.Or(os.Getenv("INV_FILE"), "inventory.json"), "data file")
	if err := global.Parse(args); err != nil {
		return flagError(err, "inv")
	}

	if global.NArg() == 0 {
		global.Usage()
		return fmt.Errorf("%w: no command given", errUsage)
	}
	command, rest := global.Arg(0), global.Args()[1:]

	inv, err := Load(*file)
	if err != nil {
		return err
	}

	changed := false
	switch command {
	case "add":
		changed, err = cmdAdd(inv, rest, out)
	case "list":
		err = cmdList(inv, rest, out)
	case "search":
		err = cmdSearch(inv, rest, out)
	case "stock":
		changed, err = cmdStock(inv, rest, out)
	case "remove":
		changed, err = cmdRemove(inv, rest, out)
	case "summary":
		cmdSummary(inv, out)
	case "export":
		err = cmdExport(inv, out)
	case "help":
		fmt.Fprint(out, usage)
	default:
		return fmt.Errorf("%w: unknown command %q (try: inv help)", errUsage, command)
	}
	if err != nil {
		return err
	}

	if changed {
		return inv.Save(*file)
	}
	return nil
}

// newFlags creates a flag set for one command. Its errors become usage errors.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return flagError(err, fs.Name())
	}
	return nil
}

// flagError turns a flag parsing error into our error. The flag package has
// already printed the problem and the usage, so we only add a short hint.
func flagError(err error, name string) error {
	if errors.Is(err, flag.ErrHelp) {
		return err // -h: not a failure
	}
	return fmt.Errorf("%w: see the usage of %q above", errUsage, name)
}

func parseID(text string) (ProductID, error) {
	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%w: invalid id %q", errUsage, text)
	}
	return ProductID(n), nil
}

// ===== Commands =====

func cmdAdd(inv *Inventory, args []string, out io.Writer) (bool, error) {
	fs := newFlags("add")
	name := fs.String("name", "", "product name (required)")
	stock := fs.Int("stock", 0, "units in stock")
	var price Money
	var category Category = CatOther
	fs.Func("price", "unit price, e.g. 1500.50 (required)", func(s string) error {
		var err error
		price, err = ParseMoney(s)
		return err
	})
	fs.Func("category", "electronics, furniture, stationery or other", func(s string) error {
		var err error
		category, err = ParseCategory(s)
		return err
	})
	if err := parseFlags(fs, args); err != nil {
		return false, err
	}

	*name = strings.TrimSpace(*name)
	switch {
	case *name == "":
		return false, fmt.Errorf("%w: add: -name is required", errUsage)
	case price == 0:
		return false, fmt.Errorf("%w: add: -price is required", errUsage)
	case *stock < 0:
		return false, fmt.Errorf("%w: add: -stock cannot be negative", errUsage)
	}
	for _, p := range inv.Products {
		if strings.EqualFold(p.Name, *name) {
			return false, fmt.Errorf("a product named %q already exists (id %d)", p.Name, p.ID)
		}
	}

	p := inv.Add(*name, category, price, *stock)
	fmt.Fprintf(out, "added #%d %s (%s) at %s, stock %d\n", p.ID, p.Name, p.Category, p.Price, p.Stock)
	return true, nil
}

func cmdList(inv *Inventory, args []string, out io.Writer) error {
	fs := newFlags("list")
	low := fs.Int("low", -1, "only products with stock at or below N")
	sortBy := fs.String("sort", "id", "id, name, price, stock or value")
	desc := fs.Bool("desc", false, "sort high to low")
	var filters []Filter
	fs.Func("category", "only this category", func(s string) error {
		c, err := ParseCategory(s)
		if err != nil {
			return err
		}
		filters = append(filters, inCategory(c))
		return nil
	})
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *low >= 0 {
		filters = append(filters, stockAtMost(*low))
	}

	compare, ok := sorters[*sortBy]
	if !ok {
		return fmt.Errorf("%w: list: unknown -sort %q (use: %s)",
			errUsage, *sortBy, strings.Join(slices.Sorted(maps.Keys(sorters)), ", "))
	}

	products := inv.Select(filters...)
	slices.SortFunc(products, func(a, b Product) int {
		result := compare(a, b)
		if *desc {
			result = -result
		}
		return cmp.Or(result, cmp.Compare(a.ID, b.ID)) // stable tie-breaker
	})
	printTable(out, products)
	return nil
}

// sorters maps a -sort value to a comparison function (Lessons 17 + 18).
var sorters = map[string]func(a, b Product) int{
	"id":    func(a, b Product) int { return cmp.Compare(a.ID, b.ID) },
	"name":  func(a, b Product) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) },
	"price": func(a, b Product) int { return cmp.Compare(a.Price, b.Price) },
	"stock": func(a, b Product) int { return cmp.Compare(a.Stock, b.Stock) },
	"value": func(a, b Product) int { return cmp.Compare(a.Value(), b.Value()) },
}

func cmdSearch(inv *Inventory, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: search: give a search term", errUsage)
	}
	term := strings.Join(args, " ")
	results := inv.Select(nameContains(term))
	if len(results) == 0 {
		fmt.Fprintf(out, "no products match %q\n", term)
		return nil
	}
	printTable(out, results)
	return nil
}

func cmdStock(inv *Inventory, args []string, out io.Writer) (bool, error) {
	if len(args) != 2 {
		return false, fmt.Errorf("%w: stock: need ID and CHANGE, e.g. stock 3 -2", errUsage)
	}
	id, err := parseID(args[0])
	if err != nil {
		return false, err
	}
	delta, err := strconv.Atoi(args[1])
	if err != nil || delta == 0 {
		return false, fmt.Errorf("%w: stock: CHANGE must be a non-zero whole number, got %q", errUsage, args[1])
	}
	p, err := inv.AdjustStock(id, delta)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(out, "#%d %s: stock is now %d\n", p.ID, p.Name, p.Stock)
	return true, nil
}

func cmdRemove(inv *Inventory, args []string, out io.Writer) (bool, error) {
	if len(args) != 1 {
		return false, fmt.Errorf("%w: remove: need exactly one ID", errUsage)
	}
	id, err := parseID(args[0])
	if err != nil {
		return false, err
	}
	p, err := inv.Remove(id)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(out, "removed #%d %s\n", p.ID, p.Name)
	return true, nil
}

func cmdSummary(inv *Inventory, out io.Writer) {
	type catTotal struct {
		products, units int
		value           Money
	}
	totals := map[Category]*catTotal{}
	var grand Money
	for _, p := range inv.Products {
		t, ok := totals[p.Category]
		if !ok {
			t = &catTotal{}
			totals[p.Category] = t
		}
		t.products++
		t.units += p.Stock
		t.value += p.Value()
		grand += p.Value()
	}

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CATEGORY\tPRODUCTS\tUNITS\tVALUE")
	for _, c := range slices.Sorted(maps.Keys(totals)) {
		t := totals[c]
		fmt.Fprintf(tw, "%s\t%d\t%d\t%s\n", c, t.products, t.units, t.value)
	}
	fmt.Fprintf(tw, "TOTAL\t%d\t\t%s\n", len(inv.Products), grand)
	tw.Flush()
}

func cmdExport(inv *Inventory, out io.Writer) error {
	w := csv.NewWriter(out)
	w.Write([]string{"id", "name", "category", "price", "stock"})
	for _, p := range inv.Products {
		w.Write([]string{
			strconv.Itoa(int(p.ID)), p.Name, string(p.Category), p.Price.String(), strconv.Itoa(p.Stock),
		})
	}
	w.Flush()
	return w.Error()
}

func printTable(out io.Writer, products []Product) {
	if len(products) == 0 {
		fmt.Fprintln(out, "no products")
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tCATEGORY\tPRICE\tSTOCK\tVALUE")
	for _, p := range products {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%d\t%s\n", p.ID, p.Name, p.Category, p.Price, p.Stock, p.Value())
	}
	tw.Flush()
}
```

</details>

### **Build and run**

```
go build -o inv .
```

A full session, starting with no data file:

```
$ ./inv add -name Laptop -category electronics -price 75000 -stock 5
added #1 Laptop (electronics) at 75000.00, stock 5

$ ./inv add -name "Office Chair" -category furniture -price 6000.5 -stock 12
added #2 Office Chair (furniture) at 6000.50, stock 12

$ ./inv add -name Mouse -category electronics -price 800 -stock 40
added #3 Mouse (electronics) at 800.00, stock 40

$ ./inv add -name "A4 Paper" -category stationery -price 450 -stock 3
added #4 A4 Paper (stationery) at 450.00, stock 3

$ ./inv add -name Desk -category furniture -price 12000 -stock 2
added #5 Desk (furniture) at 12000.00, stock 2

$ ./inv list
ID  NAME          CATEGORY     PRICE     STOCK  VALUE
1   Laptop        electronics  75000.00  5      375000.00
2   Office Chair  furniture    6000.50   12     72006.00
3   Mouse         electronics  800.00    40     32000.00
4   A4 Paper      stationery   450.00    3      1350.00
5   Desk          furniture    12000.00  2      24000.00

$ ./inv list -sort value -desc
ID  NAME          CATEGORY     PRICE     STOCK  VALUE
1   Laptop        electronics  75000.00  5      375000.00
2   Office Chair  furniture    6000.50   12     72006.00
3   Mouse         electronics  800.00    40     32000.00
5   Desk          furniture    12000.00  2      24000.00
4   A4 Paper      stationery   450.00    3      1350.00

$ ./inv list -low 3 -sort stock
ID  NAME      CATEGORY    PRICE     STOCK  VALUE
5   Desk      furniture   12000.00  2      24000.00
4   A4 Paper  stationery  450.00    3      1350.00

$ ./inv search chair
ID  NAME          CATEGORY   PRICE    STOCK  VALUE
2   Office Chair  furniture  6000.50  12     72006.00

$ ./inv stock 4 10
#4 A4 Paper: stock is now 13

$ ./inv remove 3
removed #3 Mouse

$ ./inv summary
CATEGORY     PRODUCTS  UNITS  VALUE
electronics  1         5      375000.00
furniture    2         14     96006.00
stationery   1         13     5850.00
TOTAL        4                476856.00

$ ./inv export
id,name,category,price,stock
1,Laptop,electronics,75000.00,5
2,Office Chair,furniture,6000.50,12
4,A4 Paper,stationery,450.00,13
5,Desk,furniture,12000.00,2
```

Errors go to stderr with the right exit code:

```
$ ./inv add -name laptop -category electronics -price 70000
error: a product named "Laptop" already exists (id 1)
$ echo $?
1

$ ./inv stock 5 -5
error: only 2 of "Desk" in stock, cannot remove 5
$ echo $?
1

$ ./inv stock 99 1
error: no product with id 99
$ echo $?
1

$ ./inv add -name Pen
error: invalid usage: add: -price is required
$ echo $?
2

$ ./inv add -name Pen -category food -price 10
invalid value "food" for flag -category: invalid category "food": use one of [electronics furniture stationery other]
Usage of add:
  -category value
    	electronics, furniture, stationery or other
  -name string
    	product name (required)
  -price value
    	unit price, e.g. 1500.50 (required)
  -stock int
    	units in stock
error: invalid usage: see the usage of "add" above
$ echo $?
2

$ ./inv frobnicate
error: invalid usage: unknown command "frobnicate" (try: inv help)
$ echo $?
2
```

`inventory.json` after the session (start of the file):

```json
{
  "nextId": 6,
  "products": [
    {
      "id": 1,
      "name": "Laptop",
      "category": "electronics",
      "price": 7500000,
      "stock": 5,
      "updatedAt": "2026-12-28T01:40:49Z"
    },
    {
      "id": 2,
      "name": "Office Chair",
      "category": "furniture",
      "price": 600050,
      "stock": 12,
      "updatedAt": "2026-12-28T01:40:49Z"
  ...
```

Notice `"price": 7500000`: 75000 taka stored as paisa.

### **Design notes — read these**

- **Why `Load` treats a missing file as empty:** the first `inv add` must work with no setup. Any *other* read error (permissions, broken JSON) is still reported. `errors.Is(err, os.ErrNotExist)` tells them apart.
- **Why `Save` writes a `.tmp` file and renames it:** `os.WriteFile` on the real file first truncates it, then writes. If the program crashes in between, your data is gone. `os.Rename` replaces the file in one step, so the file is always either the old version or the new one. Databases use the same idea.
- **Why `Select` returns a new slice:** `list` sorts the result. Sorting `inv.Products` directly would change the order saved to disk (Lesson 18's aliasing lesson).
- **Why `AdjustStock` uses `p := &inv.Products[i]`:** a `for _, p := range` copy would change only the copy (Lesson 9). A pointer to the slice element changes the stored product.
- **Why `NextID` is saved in the file:** if IDs were "last ID + 1", removing the last product and adding a new one would reuse its ID. Anything that remembered the old ID (an order, a CSV export) would now point to the wrong product. Never reuse IDs.
- **Why commands return `(changed bool, err error)`:** only commands that changed something save the file. `list` and `export` never write.
- **Why `cmp.Or(result, cmp.Compare(a.ID, b.ID))` in `list`:** when two products have the same price, the order would otherwise be random between runs.

## **12. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Errors printed with `fmt.Println` (to stdout)            | `fmt.Fprintln(os.Stderr, ...)` |
| Exiting with code 0 after an error                       | Return the error up to `main`, exit non-zero |
| `os.Exit` in the middle of the program (skips `defer`)   | The `run()` pattern: one `os.Exit`, in `main` |
| Reading a flag before `flag.Parse()`                     | Always `Parse()` first; before that you get the default |
| Forgetting `*` on flag values (`name` instead of `*name`) | `flag.String` returns a pointer |
| Putting flags after positional arguments                 | Flags first: `inv list -sort price`, not `inv list price -sort` |
| `-verbose false` for bool flags                          | `-verbose=false` |
| Forgetting `tw.Flush()`                                  | Nothing prints without it |
| Writing the data file directly (risk of half-written file) | Write `.tmp`, then `os.Rename` |
| Treating "file not found" as a fatal error on first run  | `errors.Is(err, os.ErrNotExist)` → start empty |

## **13. Practice exercises**

### **Exercise 1 — `wc` clone**

Write `count` that reads stdin (or a file given as an argument) and prints lines, words and characters, with flags `-l`, `-w`, `-c` to show only some. Test with `cat README.md | ./count -w`. Exit with code 1 if the file doesn't exist.

### **Exercise 2 — Password generator**

Write `pwgen` with flags `-length` (default 16), `-count` (default 1), `-symbols` (bool) and `-no-digits` (bool). Use `crypto/rand` (not `math/rand`) to pick characters. Reject `-length` below 8 with exit code 2.

### **Exercise 3 — Enum flag**

Use `flag.Func` with your `PaymentMethod` enum from Lesson 16 Exercise 3: `pay -method bkash -amount 1500.50`. Reuse `ParseMoney` for the amount.

### **Exercise 4 — Extend `inv`**

Add these commands to the capstone:

1. `inv rename ID NEW_NAME`: must keep names unique
2. `inv price ID NEW_PRICE`: update the price and `UpdatedAt`
3. `inv import`: read CSV from **stdin** (same columns as `export`, ignore `id`) and add every row. Stop at the first bad row, and report its line number on stderr **without saving anything**, so a bad file never leaves a half-imported inventory

Test with: `./inv export | ./inv -file copy.json import`.

### **Exercise 5 — Global `-json` flag**

Add a global `-json` flag. When set, `list`, `search` and `summary` print JSON instead of tables (use `json.NewEncoder(out)` with `SetIndent`). Lists with no results must print `[]`, not `null` (Lesson 18).

### **Exercise 6 — Install it**

Run `go install .` inside the `inventory` folder, then run `inv` from any directory. Find where the binary went (`go env GOPATH`, then look in `bin/`). Set `INV_FILE` in your shell config so every terminal uses the same data file.

## **Phase 2 — Completion**

**Go Core Concepts**

# **9/9 Completed**

- 11\. Strings and Runes ✅
- 12\. Packages and Modules ✅
- 13\. Go Standard Library ✅
- 14\. Working with JSON ✅
- 15\. File Handling ✅
- 16\. Custom Types, Type Conversion & Enums ✅
- 17\. Closures & Function Types ✅
- 18\. Slices & Maps Deep Dive ✅
- 19\. Building CLI Tools + Capstone ✅

Next — **Phase 3: Interfaces, Error Handling & Generics**, starting with **Lesson 20: Interfaces Basics**. Remember the `Store` you just built? The Phase 3 capstone puts it behind an interface, so the same `inv` commands can work with a JSON file **or** an in-memory store, and you'll see why `io.Writer` let `run()` print to any destination.
