# **Phase 7 — Testing + Project Structure**

## **Lesson 48: `testing` Basics**

Phase 7

Lesson 48 of 54 (Phase 7: 1 of 7)

Intermediate

In Phase 6, 31 checks tested the shop from the outside, and all of them passed. Still, there are two bugs in it that crash a request with an error 500. In this lesson, small tests find them in five thousandths of a second.

That's what tests are for: not to prove that a program is perfect, but to find mistakes **quickly**, to say **where** they are, and to make sure that they never come back.

Go has everything you need built in: the package `testing` and the command `go test`. No Jest, no configuration, no plugins.

| Jest                                   | Go |
| -------------------------------------- | --- |
| `price.test.ts`                        | `price_test.go`, in the same folder |
| `test("adds", () => { ... })`          | `func TestAdd(t *testing.T) { ... }` |
| `expect(got).toBe(want)`               | `if got != want { t.Errorf(...) }` |
| `describe` / nested tests              | `t.Run("name", func(t *testing.T) { ... })` |
| `test.each([...])`                     | A slice and a loop: a **table test** |
| `afterEach`                            | `t.Cleanup(...)` |
| `jest.useFakeTimers()`                 | `testing/synctest` |
| `jest --coverage`                      | `go test -cover` |

### **What you'll learn**

- Writing and running tests, and reading a failure
- Table tests with subtests
- `Error` or `Fatal`, and your own helpers with `t.Helper`
- Testing errors
- `t.Cleanup`, `t.TempDir` and friends
- Testing time without waiting
- Coverage, and why 100% can mean nothing
- **Project:** tests for the shop, and two real bugs

## **1. The first test**

**`price/price.go`** — can you see the mistake?

```go
// Package price reads and calculates prices in whole taka.
package price

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var ErrInvalid = errors.New("invalid price")

// Parse reads prices like "850", "1,500" and "৳74,500".
func Parse(text string) (int, error) {
	s := strings.TrimPrefix(strings.TrimSpace(text), "৳")
	n, err := strconv.Atoi(strings.ReplaceAll(s, ",", ""))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%w: %q", ErrInvalid, text)
	}
	return n, nil
}

// Discount takes percent off the price. The customer never pays more than
// the exact result: it's rounded down.
func Discount(price, percent int) int {
	return price - price*percent/100
}
```

**`price/price_test.go`**

```go
package price

import "testing"

func TestDiscount(t *testing.T) {
	got := Discount(1000, 10)
	want := 900
	if got != want {
		t.Errorf("Discount(1000, 10) = %d, want %d", got, want)
	}
}
```

- The file ends in **`_test.go`**. It's never part of the finished program
- The function begins with **`Test`** and gets a **`*testing.T`**
- **There's no `expect`.** You use an ordinary `if`. That's intentional: you don't have to learn a second language for tests
- The message has a fixed form: **what was called, what came out, what was expected.** You should be able to understand the mistake without opening the code

```
$ go test ./price
ok  	example.com/shop/price	0.002s
```

It passes. The mistake is still there. One example isn't enough.

## **2. Table tests**

Instead of writing ten almost identical functions, write a table and a loop. This is **the** Go style, and you'll find it in every project:

```go
func TestDiscount(t *testing.T) {
	tests := []struct {
		name    string
		price   int
		percent int
		want    int
	}{
		{"ten percent", 1000, 10, 900},
		{"nothing off", 1000, 0, 1000},
		{"everything off", 1000, 100, 0},
		{"rounded down", 999, 10, 899}, // exactly 899.1
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Discount(tt.price, tt.percent); got != tt.want {
				t.Errorf("Discount(%d, %d) = %d, want %d", tt.price, tt.percent, got, tt.want)
			}
		})
	}
}
```

(In the file, it replaces the first version. `t.Run` starts a **subtest** with its own name.)

```
--- FAIL: TestDiscount (0.00s)
    --- FAIL: TestDiscount/rounded_down (0.00s)
        price_test.go:22: Discount(999, 10) = 900, want 899
```

There it is. 10% of 999 is 99.9. In Go, `999*10/100` is 99, so the **discount** is rounded down, and the customer pays too much. The comment promises the opposite. The solution:

```go
return price * (100 - percent) / 100
```

**Which cases belong in a table?**

| Kind | Example |
| ---- | --- |
| The normal case | 10% of 1000 |
| **The limits**, and one step beyond | 0%, 100%. At most 20 characters: test 20 **and** 21 |
| Empty and zero | `""`, `nil`, `0` |
| Odd ones | 999, spaces, Bangla text |
| Every bug you've ever had | So that it doesn't return |

Most mistakes sit at the limits: `<` instead of `<=`.

## **3. `go test`**

| Command | Does |
| ------- | --- |
| `go test ./...`          | All tests in all packages |
| `go test -v ./price`     | Shows every single test |
| `go test -run Discount ./price` | Only tests whose name contains this |
| `go test -run 'TestDiscount/rounded' ./price` | Only this subtest |
| `go test -race ./...`    | With the race detector. **Always in CI** |
| `go test -count=20 ./...` | 20 times, to find tests that fail only sometimes |
| `go test -shuffle=on ./...` | In random order, to find tests that depend on each other |
| `go test -short ./...`   | Tests can skip slow parts: `if testing.Short() { t.Skip("slow") }` |

If nothing has changed, Go doesn't run the tests again and says `(cached)`. `-count=1` forces it.

## **4. Testing errors**

```go
func TestParse(t *testing.T) {
	tests := []struct {
		text    string
		want    int
		wantErr error
	}{
		{text: "850", want: 850},
		{text: "1,500", want: 1500},
		{text: " ৳74,500 ", want: 74500},
		{text: "", wantErr: ErrInvalid},
		{text: "-5", wantErr: ErrInvalid},
		{text: "12.50", wantErr: ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, err := Parse(tt.text)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Parse(%q) error = %v, want %v", tt.text, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("Parse(%q) = %d, want %d", tt.text, got, tt.want)
			}
		})
	}
}
```

- **`t.Errorf`** notes a failure and **continues**. That's the normal choice, because you see all the problems at once
- **`t.Fatalf`** ends this test immediately. Use it when continuing makes no sense, for example when the setup has failed
- **`errors.Is`**, never the text of the message. If `wantErr` is `nil`, `errors.Is(nil, nil)` is true, so the same line serves both cases
- Never call `t.Fatal` in another goroutine. It would only end that one

**Comparing larger values:** `==` works for structs without slices and maps. Otherwise: `slices.Equal`, `maps.Equal`, `bytes.Equal`, and `reflect.DeepEqual` for anything else. In larger projects you'll often see the package `github.com/google/go-cmp`, which shows the exact difference.

## **5. Helpers**

If you do the same check many times, write a function. But then the message points to the wrong place:

```go
func check(t *testing.T, got, want string) {
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
```

The failure is reported in the line of `t.Errorf`, **inside** the helper. With ten calls, which one was it? One line solves it:

```go
func check(t *testing.T, got, want string) {
	t.Helper() // report the line of the CALLER
	// ...
}
```

### **Setting up and cleaning up**

`t` can do a lot of the work for you, and it tidies up by itself:

| Call | Does |
| ---- | --- |
| `t.TempDir()`            | A new empty folder, deleted afterwards |
| `t.Setenv("KEY", "x")`   | Sets an environment variable, restores it afterwards |
| `t.Context()`            | A context that's cancelled when the test ends |
| `t.Cleanup(func() {...})` | Your own tidying up. Runs even after `t.Fatal`, the last one first |

`t.Cleanup` is better than `defer` in **helpers**: `defer` would run at the end of the helper, but `Cleanup` waits for the end of the test. That way, a helper such as `openTestDB(t)` can clean up after itself.

### **In parallel**

With `t.Parallel()` at the beginning of a test, it runs at the same time as others. Four subtests that each wait 200ms take 0.2 seconds instead of 0.8. It's worth it for slow tests, but they mustn't share anything. For tests that take a millisecond, leave it out.

## **6. Time without waiting**

A background job must be stopped after 10 seconds. Do you really want to wait 10 seconds in each test? Since Go 1.25, there's `testing/synctest`: inside its **bubble**, the clock is artificial.

```go
func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 24*time.Hour)
		defer cancel()
		<-ctx.Done()
		if got := time.Since(start); got != 24*time.Hour {
			t.Errorf("waited %v", got)
		}
	})
}
```

```
--- PASS: TestTimeout (0.00s)
```

A whole day in 0.00 seconds, and **exactly** 24 hours, not 24 hours and 3 milliseconds. As soon as all goroutines in the bubble are waiting, the clock jumps to the next event.

Two rules: all goroutines that start in the bubble must also **end** there. And it doesn't work with real network connections, because the bubble can't know when an answer will arrive.

**Never `time.Sleep(100 * time.Millisecond)` and hope that it's enough.** On a busy CI computer it isn't, and then the test fails every twentieth time. Such "flaky" tests are worse than none, because everybody learns to ignore them.

The other method, which you've used since Lesson 26: pass in the clock, `now func() time.Time`. Both are fine.

## **7. Coverage**

```
$ go test -cover ./price
ok  	example.com/shop/price	0.002s	coverage: 100.0% of statements
```

And as a picture in the browser, with green and red lines:

```
go test -coverprofile=cover.out ./price
go tool cover -html=cover.out
```

Now a warning. This function has a mistake, and this test covers it 100%:

```go
func Grade(points int) string {
	if points >= 80 {
		return "A"
	}
	if points >= 60 {
		return "C" // wrong: should be B
	}
	return "F"
}

func TestGrade(t *testing.T) {
	Grade(90)
	Grade(70)
	Grade(10)
}
```

```
ok  	example.com/shop/misc	0.002s	coverage: 100.0% of statements
```

**Coverage counts which lines ran, not whether anybody looked at the result.** So read it the other way round: a red line is definitely untested. A green line says nothing.

**Which number is good?** For business rules, aim high (80% and more). For `main.go`, 0% is all right. And don't write tests just for the number.

**A better question:** if I break this line, does a test fail? Try it. The project does exactly that.

## **8. What makes a good test?**

- **It tests behaviour, not the inside.** "An order with 21 items is refused", not "the function `IndexFunc` is called". Otherwise, you have to rewrite the tests after every improvement
- **It's independent.** It passes alone, in any order, and twice in a row
- **It's boring.** No clever loops, no calculation of the expected value. Write `899`, not `999 * 90 / 100`: otherwise you copy the mistake into the test
- **It has failed at least once.** Before you trust a test, you must have seen it red

**What doesn't need a test?** Code without decisions: simple assignments, generated code, the standard library.

**For every bug: first a test that shows it, then the fix.** Then you know that it was really the bug, and that it's really gone.

(Tests in `package price` can also use private functions. With `package price_test` in the same folder, a test sees only what's public, like a real user of the package. Both are common.)

## **9. Practical project — Tests for the shop**

We test the capstone of Lesson 47. Use your own, or the finished one:

```
cp -r _start/shopapi .
go get golang.org/x/crypto@v0.47.0 github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
go mod tidy
```

You **don't** need a database today. We test the parts that can work without one: the rules for products and orders, and the background jobs. HTTP follows in Lesson 49, and the database in Lesson 51.

**`shopapi/helpers_test.go`**

```go
package main

import (
	"errors"
	"maps"
	"slices"
	"testing"
)

// checkFields fails unless err complains about exactly these fields.
// No fields means: err must be nil.
func checkFields(t *testing.T, err error, want ...string) {
	t.Helper()
	if len(want) == 0 {
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		return
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got error %v, want an *APIError about %q", err, want)
	}
	got := slices.Sorted(maps.Keys(apiErr.Fields))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got problems with %q, want %q", got, want)
	}
}
```

**`shopapi/product_test.go`**

```go
package main

import (
	"strings"
	"testing"
)

func TestProductValidate(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Product) // starts from a valid product
		want   []string       // fields with a problem
	}{
		{"valid", func(p *Product) {}, nil},
		{"no id", func(p *Product) { p.ID = "" }, []string{"id"}},
		{"small letters in id", func(p *Product) { p.ID = "lap-1" }, []string{"id"}},
		{"two dashes", func(p *Product) { p.ID = "LAP--1" }, []string{"id"}},
		{"longest id", func(p *Product) { p.ID = strings.Repeat("A", 20) }, nil},
		{"id too long", func(p *Product) { p.ID = strings.Repeat("A", 21) }, []string{"id"}},
		{"longest name, in Bangla", func(p *Product) { p.Name = strings.Repeat("ক", 100) }, nil},
		{"name too long", func(p *Product) { p.Name = strings.Repeat("ক", 101) }, []string{"name"}},
		{"unknown category", func(p *Product) { p.Category = "cars" }, []string{"category"}},
		{"free", func(p *Product) { p.Price = 0 }, []string{"price"}},
		{"sold out is fine", func(p *Product) { p.Stock = 0 }, nil},
		{"negative stock", func(p *Product) { p.Stock = -1 }, []string{"stock"}},
		{"everything wrong", func(p *Product) { *p = Product{Stock: -1} },
			[]string{"id", "name", "category", "price", "stock"}},

		// What the database can't store must be refused here.
		{"price too large for the column", func(p *Product) { p.Price = 3_000_000_000 }, []string{"price"}},
		{"stock too large for the column", func(p *Product) { p.Stock = 3_000_000_000 }, []string{"stock"}},
		{"zero character in name", func(p *Product) { p.Name = "a\x00b" }, []string{"name"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Product{ID: "LAP-1", Name: "Laptop", Category: "computers", Price: 74500, Stock: 10}
			tt.change(&p)
			checkFields(t, p.validate(), tt.want...)
		})
	}
}
```

**`shopapi/order_test.go`**

```go
package main

import (
	"fmt"
	"testing"
)

func TestOrderRequestValidate(t *testing.T) {
	// many returns n different, valid lines.
	many := func(n int) []OrderLine {
		var lines []OrderLine
		for i := range n {
			lines = append(lines, OrderLine{fmt.Sprintf("P-%d", i), 1})
		}
		return lines
	}
	tests := []struct {
		name  string
		items []OrderLine
		want  []string
	}{
		{"one item", []OrderLine{{"LAP-1", 1}}, nil},
		{"no items", nil, []string{"items"}},
		{"20 items", many(20), nil},
		{"21 items", many(21), []string{"items"}},
		{"largest quantity", []OrderLine{{"LAP-1", 100}}, nil},
		{"quantity too large", []OrderLine{{"LAP-1", 101}}, []string{"items[0].quantity"}},
		{"quantity zero", []OrderLine{{"LAP-1", 0}}, []string{"items[0].quantity"}},
		{"second line is wrong", []OrderLine{{"LAP-1", 1}, {"", 1}}, []string{"items[1].productId"}},
		{"same product twice", []OrderLine{{"LAP-1", 1}, {"MOU-1", 1}, {"LAP-1", 2}}, []string{"items[2].productId"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkFields(t, OrderRequest{Items: tt.items}.validate(), tt.want...)
		})
	}
}
```

**`shopapi/lifecycle_test.go`** — time limits and panics in background jobs

```go
package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// newBackground returns a Background and the log it writes.
func newBackground() (*Background, *bytes.Buffer) {
	log := &bytes.Buffer{}
	return &Background{logger: slog.New(slog.NewTextHandler(log, nil))}, log
}

func TestBackgroundStopsSlowJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bg, log := newBackground()
		start := time.Now()
		bg.Go("email", 10*time.Second, func(ctx context.Context) error {
			return pause(ctx, time.Hour)
		})
		if err := bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 10*time.Second {
			t.Errorf("the job was stopped after %v, want 10s", took)
		}
		if !strings.Contains(log.String(), "background job failed") {
			t.Errorf("the failure isn't in the log: %s", log)
		}
	})
}

func TestBackgroundSurvivesPanic(t *testing.T) {
	bg, log := newBackground()
	bg.Go("bad job", time.Second, func(context.Context) error { panic("oh no") })
	if err := bg.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "oh no") {
		t.Errorf("the panic isn't in the log: %s", log)
	}
}

func TestBackgroundWaitGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bg, _ := newBackground()
		bg.Go("long job", time.Minute, func(ctx context.Context) error {
			return pause(ctx, 30*time.Second)
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := bg.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Wait() = %v, want DeadlineExceeded", err)
		}
		// synctest wants every goroutine to end, so let the job finish.
		if err := bg.Wait(t.Context()); err != nil {
			t.Error(err)
		}
	})
}
```

### **Run them**

```
$ go test ./shopapi
--- FAIL: TestProductValidate (0.00s)
    --- FAIL: TestProductValidate/price_too_large_for_the_column (0.00s)
        product_test.go:38: got error <nil>, want an *APIError about ["price"]
    --- FAIL: TestProductValidate/stock_too_large_for_the_column (0.00s)
        product_test.go:38: got error <nil>, want an *APIError about ["stock"]
    --- FAIL: TestProductValidate/zero_character_in_name (0.00s)
        product_test.go:38: got error <nil>, want an *APIError about ["name"]
FAIL
```

**These are real bugs,** not ones that were hidden for this lesson. If you send them to Lesson 47's finished shop, you get this:

```
{"id":"A-1","name":"Yacht",...,"price":3000000000}   → 500 internal error
{"id":"A-2","name":"a\u0000b",...}                   → 500 internal error
```

The log says why:

```
3000000000 is greater than maximum value for int4
invalid byte sequence for encoding "UTF8": 0x00
```

Go's `int` has 64 bits, but the column `integer` has only 32. And PostgreSQL can't store the character with the number 0 in a text. In Phase 5, both were allowed, because a Go map stores everything. **The move to the database changed the rules, and nobody noticed.** The customer's mistake looks like ours, and the log fills up with errors.

### **Fix them**

In `shopapi/product.go`, import `"unicode"`, add a constant:

```go
// maxNumber is far above any real price, and fits into the integer columns.
const maxNumber = 1_000_000_000
```

and three lines in `validate`, each next to the other checks of its field:

```go
	bad.check(!strings.ContainsFunc(p.Name, unicode.IsControl), "name", "must not contain control characters")
	bad.check(p.Price <= maxNumber, "price", "is too large")
	bad.check(p.Stock <= maxNumber, "stock", "is too large")
```

```
$ go test -race -cover ./shopapi
ok  	example.com/shop/shopapi	1.018s	coverage: 7.6% of statements
```

7.6% looks poor. But look closer, with `go test -coverprofile=cover.out ./shopapi` and `go tool cover -func=cover.out`:

```
order.go:46:       validate     100.0%
product.go:72:     validate     100.0%
lifecycle.go:54:   Go           100.0%
lifecycle.go:72:   Wait         100.0%
lifecycle.go:87:   serve          0.0%
pgorders.go:17:    PlaceOrder     0.0%
```

The rules are covered completely, and everything that needs HTTP or a database not at all. That's the plan for the next lessons.

### **Are the tests any good?**

Break something on purpose, run the tests, and undo it:

| Change | What fails |
| ------ | --- |
| `len(p.ID) <= 20` → `<= 21`                   | `id_too_long` |
| Count the bytes of the name instead of the characters | `longest_name,_in_Bangla` |
| Look for duplicates only in the first line    | `same_product_twice` |
| `Stock >= 0` → `Stock >= -5`                  | `negative_stock`, `everything_wrong` |
| No time limit for background jobs             | `TestBackgroundStopsSlowJobs` |

Every change is noticed, and the **name** of the test already says what's wrong.

### **What did we practice?**

- **Each case begins with a valid product and breaks one thing.** So it's clear what's being tested. Otherwise, every line would need five fields, and a second mistake could hide the first
- **`checkFields` compares ALL the fields** that are reported. A test that only looks for "some error" would also pass if the wrong rule had complained
- **"longest" and "too long" come in pairs.** Only both together fix the limit
- **`many(20)` and `many(21)`** build long input. The expected result is still written out by hand
- **`newBackground` returns the log, too.** It writes into a `bytes.Buffer`, because the logger accepts any `io.Writer` (Lesson 22)
- **`TestBackgroundWaitGivesUp` waits a second time** at the end. Without it, a goroutine would be left over, and `synctest` reports `blocked goroutines remain`. It's a leak detector for free

## **10. Common mistakes**

| Mistake                                            | Fix |
| -------------------------------------------------- | --- |
| Only the normal case                               | Limits, empty values, strange values |
| `t.Errorf("wrong")`                                | What was called, what came out, what was expected |
| Comparing error messages                           | `errors.Is`, `errors.As` |
| `t.Fatal` for every check                          | `t.Error`, so that you see all failures |
| A helper without `t.Helper()`                      | First line of every helper |
| `time.Sleep` in tests                              | `synctest`, channels, or an injected clock |
| Tests that need each other or a certain order      | Each one prepares what it needs. Check with `-shuffle=on` |
| The expected value calculated with the same formula | Write down the number |
| Writing tests only for coverage                    | Ask: "What if somebody breaks this line?" |
| "The tests are green, so it's correct"             | They only know what somebody thought of |

## **11. Practice exercises**

### **Exercise 1 — An old friend**

Take a function from Phase 1 or 2 that you wrote yourself, and write a table test with at least 8 cases. Did you find a mistake?

### **Exercise 2 — Test first**

Write the tests for `Parse` **before** the code, for a new rule: prices such as `"1.5k"` (1500) and `"2 lakh"` (200000) are also allowed. Only when the tests fail do you change the function.

### **Exercise 3 — Emails**

`Auth.Register` checks the email address and the password, but it needs a database. Move the checks into their own function `validateCredentials(email, password string) error`, and test it: 9, 10, 72 and 73 characters, Bangla letters (how many bytes?), `Rahim <rahim@example.com>`.

### **Exercise 4 — One more bug**

A **search** in Lesson 47 with a zero character (`GET /products?search=%00`) also gives an error 500. So does `GET /products/a%00b`. Where should this be checked? Write the test first.

### **Exercise 5 — A flaky test**

```go
func TestCounter(t *testing.T) {
	n := 0
	for range 100 {
		go func() { n++ }()
	}
	time.Sleep(10 * time.Millisecond)
	if n != 100 {
		t.Errorf("n = %d", n)
	}
}
```

Run it with `-count=1000`, then with `-race`. What are the two mistakes? Correct the test so that it's right every time.

### **Exercise 6 — Find the problems**

```go
func TestStuff(t *testing.T) {
	os.Setenv("CURRENCY", "BDT")
	p, err := Parse("1,500")
	if err != nil {
		t.Error(err.Error() == "invalid price")
	}
	if p != 1000+500 {
		t.Error("failed")
	}
	want := 999 - 999*10/100
	if Discount(999, 10) != want {
		t.Error("failed")
	}
	go func() {
		if _, err := Parse(""); err == nil {
			t.Fatal("no error")
		}
	}()
}
```

At least six things could be better. One of them hides a real bug.

### **Bonus — Examples that are tests**

A function `ExampleParse` with a comment `// Output: 1500` appears in the documentation **and** is run by `go test`. Write one for `Parse`, and look at it with `go doc -all ./price`. What happens if the output is wrong?

## **Phase 7 progress**

**Testing + Project Structure**

# **1/7**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP
- 50\. Fakes & Mocks via Interfaces
- 51\. Integration Tests
- 52\. Benchmarks & Fuzzing
- 53\. Project Layout & Dependency Injection
- 54\. Tooling + Phase 7 capstone

Next lesson — **Lesson 49: Testing HTTP**: handlers and middleware, without opening a port. With `httptest`, a request is an ordinary function call, and you can finally test the panic recovery, the request IDs and "who may do what" one by one.
