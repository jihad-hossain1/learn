# **Phase 7 — Testing + Project Structure**

## **Lesson 52: Benchmarks & Fuzzing**

Phase 7

Lesson 52 of 54 (Phase 7: 5 of 7)

Intermediate

Up to now, your tests have asked: does this example give the right answer? This lesson adds two more questions:

- **Benchmark:** how long does it take, and how much memory does it need?
- **Fuzzing:** is there an input that nobody has thought of, and that breaks it?

Both are part of `go test`. And both will find something in our shop: an order that costs the server 20 milliseconds just to say "no", and an email address that causes a 500.

| Node.js                          | Go |
| -------------------------------- | --- |
| `benchmark.js`, `tinybench`, `vitest bench` | `func BenchmarkX(b *testing.B)` |
| `fast-check` (random inputs)     | `func FuzzX(f *testing.F)` |
| `console.time()`                 | Please don't, not in Go either |

### **What you'll learn**

- Benchmarks with `b.Loop`
- Comparing two versions honestly, with `benchstat`
- Why the "slow" solution is sometimes the faster one
- Fuzzing: what to check when you don't know the input
- What fuzzing finds in a second, and what it never finds
- **Project:** two real problems in the shop

## **1. A first benchmark**

An order may not contain the same product twice. There are two ways to check that:

**`dup/dup.go`**

```go
// Package dup finds out whether a list contains something twice.
package dup

import "slices"

// Nested compares every ID with the ones before it.
func Nested(ids []string) bool {
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			return true
		}
	}
	return false
}

// Map remembers which IDs it has seen.
func Map(ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return true
		}
		seen[id] = true
	}
	return false
}
```

`Nested` looks at the whole list again and again. For 3000 IDs, that's about 4.5 million comparisons. `Map` goes through the list only once. Which one would you take?

**`dup/dup_test.go`**

```go
package dup

import (
	"fmt"
	"testing"
)

func BenchmarkDup(b *testing.B) {
	for _, n := range []int{5, 20, 100, 3000} {
		ids := make([]string, n) // all different: the worst case
		for i := range ids {
			ids[i] = fmt.Sprintf("P-%d", i)
		}
		b.Run(fmt.Sprintf("impl=nested/n=%d", n), func(b *testing.B) {
			for b.Loop() {
				Nested(ids)
			}
		})
		b.Run(fmt.Sprintf("impl=map/n=%d", n), func(b *testing.B) {
			for b.Loop() {
				Map(ids)
			}
		})
	}
}
```

```
$ go test -run '^$' -bench . -benchmem ./dup
BenchmarkDup/impl=nested/n=5-12         	20787723	        59.22 ns/op	       0 B/op	       0 allocs/op
BenchmarkDup/impl=map/n=5-12            	 9181183	       130.1 ns/op	       0 B/op	       0 allocs/op
...
```

- **`b.Loop()`** repeats the body until the result is reliable, for about a second. What you prepare **before** the loop isn't measured
- **`-bench .`** starts the benchmarks. Without it, `go test` ignores them
- **`-run '^$'`** switches off the normal tests
- The columns: how many times it ran, the time for **one** run, memory for one run, and how many times memory was requested. The `-12` is the number of CPUs

## **2. Never trust one number**

Run the same benchmark twice, and you'll get two different results. Is the new version really 5% faster, or was your music player just quiet? **`benchstat`** answers that with statistics:

```
go install golang.org/x/perf/cmd/benchstat@fd4a688df892
```

(`@latest` needs Go 1.26. The program ends up in `~/go/bin`.)

```
go test -run '^$' -bench . -benchmem -count=10 -benchtime 100ms ./dup > dup.txt
benchstat -col /impl dup.txt
```

```
              │     nested     │                  map                   │
              │     sec/op     │    sec/op      vs base                 │
Dup/n=5-12        58.23n ±  4%   130.25n ±  1%  +123.70% (p=0.000 n=10)
Dup/n=20-12       483.8n ±  5%   1511.0n ±  2%  +212.35% (p=0.000 n=10)
Dup/n=100-12     15.564µ ±  2%    8.600µ ± 11%   -44.74% (p=0.000 n=10)
Dup/n=3000-12   11280.7µ ± 39%    553.4µ ± 21%   -95.09% (p=0.000 n=10)
```

Surprised? For 20 IDs, the "bad" solution is **three times faster**. Going through a short list costs almost nothing, but a map needs memory and has to compute a hash for every ID. With 100, the map wins. Our orders have at most 20 lines, so the shop does the right thing.

How to read it:

- **`± 4%`** is how much the 10 runs differed. Above about 10%, close your other programs and measure again
- **`p=0.000`** says how likely such a difference would be by pure luck. Below 0.05, benchstat believes it
- **`~`** means: no difference that can be proved. That's a result, too
- **`-count=10`** is a good minimum. With only a few runs, benchstat can't say much. **`-benchtime 100ms`** keeps the ten runs short
- **`-col /impl`** compares the parts of the names after `impl=`. For "before and after", use two files: `benchstat old.txt new.txt`

How important is a quiet computer? While I was writing this, another program was compiling in the background. The very same `map/n=20` suddenly took 4720 ns instead of 1511. So compare only numbers from the same computer, measured one right after the other.

## **3. Three traps**

### **Trap 1: The compiler removes your code**

In older code, you'll see `for i := 0; i < b.N; i++`. It still works, but look at this:

```go
func withVAT(price int) int { return price + price*15/100 }
```

```
BenchmarkOldStyle-12    	1000000000	         0.2760 ns/op
BenchmarkLoop-12        	687454160	         1.754 ns/op
```

0.28 ns is about one step of the CPU. Nobody can multiply and divide in that time. The compiler saw that the result is never used, and removed the call. We measured an empty loop! **`b.Loop`** (since Go 1.24) prevents that. Always use it. If a result looks too good to be true, it isn't true.

### **Trap 2: Changing data inside the loop**

If you sort a slice in the loop, it's already sorted from the second round on. Make a copy in every round, and remember that the copy is then measured, too.

### **Trap 3: The wrong size**

A benchmark with 3 lines says nothing about 3000. Always measure several sizes: the normal one, and **the largest that a stranger can send you**.

## **4. Fuzzing**

This function shortens names for phones. It has a test, and the test passes.

**`short/short.go`**

```go
// Package short shortens texts for small screens.
package short

// Text cuts s to at most max bytes, and marks the cut with "...".
func Text(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}
```

**`short/short_test.go`**

```go
package short

import (
	"testing"
	"unicode/utf8"
)

func TestText(t *testing.T) {
	if got := Text("Gaming Mouse", 9); got != "Gaming..." {
		t.Errorf("got %q", got)
	}
}

func FuzzText(f *testing.F) {
	f.Add("Gaming Mouse", 9) // examples to start from
	f.Add("Mouse", 9)
	f.Fuzz(func(t *testing.T, s string, max int) {
		if max < 3 || !utf8.ValidString(s) {
			t.Skip() // not allowed anyway
		}
		got := Text(s, max)
		if len(got) > max {
			t.Errorf("Text(%q, %d) = %q, that's %d bytes", s, max, got, len(got))
		}
		if !utf8.ValidString(got) {
			t.Errorf("Text(%q, %d) = %q, which isn't valid UTF-8", s, max, got)
		}
	})
}
```

With fuzzing, Go invents the inputs. So you can't write down the expected **answer**. Instead you check what must **always** be true, a **property**: never longer than `max`, always valid UTF-8.

- **`f.Add`** gives examples to start from, the **seeds**. Go changes them in thousands of ways
- **The function in `f.Fuzz`** gets one invented input each time. The types must be the same as in `f.Add`
- Go watches which lines of your code are reached, and continues with inputs that reach **new** ones. That makes it much better than pure chance

```
$ go test -fuzz FuzzText -fuzztime 20s ./short
--- FAIL: FuzzText (1.35s)
    --- FAIL: FuzzText (0.00s)
        short_test.go:26: Text("钪ع", 4) = "\xe9...", which isn't valid UTF-8

    Failing input written to testdata/fuzz/FuzzText/6770caed5e95a503
    To re-run:
    go test -run=FuzzText/6770caed5e95a503
```

It took about a second. We cut in the middle of a character (Lesson 11's old problem: `len` counts bytes). Every Bangla name would have been a victim. The fix:

```go
	end := max - 3
	for end > 0 && !utf8.RuneStart(s[end]) { // in the middle of a character?
		end--
	}
	return s[:end] + "..."
```

(And `import "unicode/utf8"`.)

**The best part is the file** in `testdata/fuzz/`. From now on, **every normal** `go test` tries this input again, without `-fuzz`. Commit it with your code. The bug can never come back unnoticed.

### **Good properties**

| Property | Example |
| --- | --- |
| It never crashes | Any function that reads foreign data |
| There and back again | `decode(encode(x)) == x` |
| Doing it twice changes nothing | `normalize(normalize(x)) == normalize(x)` |
| Two solutions agree | `Nested(ids) == Map(ids)` |
| Never **our** fault | No request gives a 500 |

### **Rules**

- `-fuzz` runs **one** fuzz test in **one** package. If the name fits several, use `-fuzz '^FuzzText$'`
- Without `-fuzztime`, it runs until it finds something, or until you press Ctrl+C
- It uses all CPUs. On a laptop, `-parallel 4` keeps the fan quiet
- The code must be fast, and must not keep anything from one input to the next
- "Found nothing" isn't a proof. It only means: nothing found **so far**

## **5. Practical project — The shop under pressure**

Continue with your `shopapi` from Lesson 51, or take the finished one.

```
cp -r _start/shopapi .
go get golang.org/x/crypto@v0.47.0 github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
go mod tidy
```

### **Step 1 — Helpers for all three**

`*testing.T`, `*testing.B` and `*testing.F` have a common interface: **`testing.TB`**. Change only the type of `t` in these four helpers, and benchmarks and fuzz tests can use them, too:

```go
func request(t testing.TB, h http.Handler, ...)           // http_test.go
func (shop *testShop) as(t testing.TB, user, ...)         // fakes_test.go
func newDB(t testing.TB) *sql.DB                          // testdb_test.go
func newStore(t testing.TB, products ...Product) *PGStore // pgstore_test.go
```

### **Step 2 — The most expensive order**

**`shopapi/bench_test.go`**

```go
package main

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkOrderValidate(b *testing.B) {
	for _, n := range []int{1, 20, 3000} {
		var req OrderRequest
		for i := range n {
			req.Items = append(req.Items, OrderLine{fmt.Sprintf("P-%d", i), 1})
		}
		b.Run(fmt.Sprintf("lines=%d", n), func(b *testing.B) {
			for b.Loop() {
				req.validate()
			}
		})
	}
}

// The most expensive order that fits into 64 KiB.
func BenchmarkHugeOrder(b *testing.B) {
	var body strings.Builder
	body.WriteString(`{"items":[{"productId":"X"}`)
	for i := 0; body.Len() < maxBody-50; i++ {
		fmt.Fprintf(&body, `,{"productId":"%x"}`, i)
	}
	body.WriteString(`]}`)
	shop := newShop()
	for b.Loop() {
		if resp := shop.as(b, "rahim", "POST", "/orders", body.String()); resp.StatusCode != 422 {
			b.Fatal(resp.StatusCode)
		}
	}
}
```

```
$ go test -run '^$' -bench Order -benchmem -count=10 -benchtime 100ms ./shopapi > old.txt
```

A normal order with 20 lines takes 6 µs. But with 3000 lines, `validate` takes **9.5 ms**, and the whole request **20 ms**, only to answer "at most 20 items". A server with 12 CPUs could be kept busy with about 600 of these small requests per second.

`validate` notices at once that there are too many lines. But then it goes on, and compares all of them with each other. The fix in **`shopapi/order.go`**, right after the two checks of `len(r.Items)`:

```go
	if len(bad) > 0 {
		return bad.err() // don't look at thousands of lines
	}
```

```
$ go test -run '^$' -bench Order -benchmem -count=10 -benchtime 100ms ./shopapi > new.txt
$ benchstat old.txt new.txt
                            │     old.txt      │                new.txt                │
                            │      sec/op      │    sec/op     vs base                 │
OrderValidate/lines=1-12          312.6n ±  5%   321.1n ±  6%         ~ (p=0.592 n=10)
OrderValidate/lines=20-12         5.905µ ± 10%   5.909µ ± 27%         ~ (p=0.529 n=10)
OrderValidate/lines=3000-12   9496375.5n ± 17%   176.3n ±  7%  -100.00% (p=0.000 n=10)
HugeOrder-12                     20.382m ± 18%   1.559m ±  7%   -92.35% (p=0.000 n=10)
```

Normal orders are as fast as before (`~`), and the huge one is 13 times cheaper. The rest is reading 64 KiB of JSON.

You'll also see **81 allocations** for 20 lines. They come from texts such as `items[7].quantity`, which are built even if nothing is wrong. We could avoid that. But 6 µs is nothing next to a database query that easily takes a hundred times longer. **Measure first, and then leave most things as they are.**

### **Step 3 — Strangers with too much time**

Start the test database from Lesson 51, and set `TEST_DATABASE_URL`.

**`shopapi/fuzz_test.go`**

```go
//go:build integration

package main

import (
	"encoding/json"
	"math"
	"net/url"
	"testing"
)

// newFuzzShop has fake users, and everything else is real.
func newFuzzShop(f *testing.F) *testShop {
	shop, store := newShop(), newStore(f)
	shop.Server.store, shop.Server.orders = store, store
	return shop
}

// Whatever a stranger looks for, it's never OUR error.
func FuzzSearch(f *testing.F) {
	shop := newFuzzShop(f)
	f.Add("mouse", "LAP-1")
	f.Fuzz(func(t *testing.T, search, id string) {
		for _, address := range []string{
			"/products?search=" + url.QueryEscape(search),
			"/products/" + url.PathEscape(id),
		} {
			if resp := shop.as(t, "", "GET", address, ""); resp.StatusCode >= 500 {
				t.Errorf("GET %s = %d", address, resp.StatusCode)
			}
		}
	})
}

// A product is either refused, or saved exactly as it was sent.
func FuzzCreateProduct(f *testing.F) {
	shop := newFuzzShop(f)
	f.Add("LAP-1", "Laptop", 74500, 3)
	f.Add("LAP-1", "Laptop", math.MaxInt, 3) // fuzzing rarely gets there by itself
	f.Add("LAP-1", "Laptop", 74500, math.MaxInt)
	f.Fuzz(func(t *testing.T, id, name string, price, stock int) {
		body, err := json.Marshal(ProductRequest{ID: id, Name: name, Category: "computers", Price: price, Stock: &stock})
		if err != nil {
			t.Fatal(err)
		}
		resp := shop.as(t, "admin", "POST", "/products", string(body))
		if resp.StatusCode == 422 {
			return
		}
		if resp.StatusCode != 201 {
			t.Fatalf("POST %s = %d", body, resp.StatusCode)
		}
		sent := decode[Product](t, resp)
		location := resp.Header.Get("Location")
		if saved := decode[Product](t, shop.as(t, "", "GET", location, "")); saved != sent {
			t.Errorf("sent %+v, saved %+v", sent, saved)
		}
		if resp := shop.as(t, "admin", "DELETE", location, ""); resp.StatusCode != 204 {
			t.Errorf("DELETE %s = %d", location, resp.StatusCode)
		}
	})
}
```

```
go test -tags integration -run '^$' -fuzz '^FuzzSearch$' -fuzztime 30s ./shopapi
go test -tags integration -run '^$' -fuzz '^FuzzCreateProduct$' -fuzztime 30s ./shopapi
```

Both find nothing. That's good news, but do these tests work at all? In Lesson 51, you had to be **told** about the zero character. Bring that bug back: in `database.go`, change `"22021"` to `"x"`, and start `FuzzSearch` again:

```
--- FAIL: FuzzSearch (0.39s)
    --- FAIL: FuzzSearch (0.00s)
        fuzz_test.go:29: GET /products/%B4 = 500
```

**Less than a second,** with nobody telling Go what to look for. Look at the file in `shopapi/testdata/fuzz/FuzzSearch/`:

```
go test fuzz v1
string("0")
string("\xb4")
```

This time it's a byte that isn't valid UTF-8, and not a zero character. PostgreSQL gives the same error for both. Undo the change, and keep the file.

### **Step 4 — What fuzzing doesn't find**

Fuzzing is good at **strange** inputs. It's bad at **large** ones. I removed the limit for prices (the bug from Lesson 48) and let it run for 10 seconds: nothing. Go changes numbers in small steps, and doesn't get from 74500 to 2 billion.

So you have to ask that question yourself: **what's the largest value that we accept, and does it fit?**

**`shopapi/limits_test.go`**

```go
//go:build integration

package main

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
)

// What our rules allow must also fit into the database.
func TestLargestProduct(t *testing.T) {
	t.Parallel()
	want := product(strings.Repeat("A", 20), strings.Repeat("ক", 100), "computers", maxNumber, maxNumber)
	if err := want.validate(); err != nil {
		t.Fatal(err)
	}
	store := newStore(t, want)
	if got, err := store.Get(t.Context(), want.ID); err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestLongestEmail(t *testing.T) {
	t.Parallel()
	_, _, routes := newRealShop(t)
	var random strings.Builder // PostgreSQL would compress "aaaa..."
	for random.Len() < 10_000 {
		random.WriteString(rand.Text())
	}
	for length, want := range map[int]int{254: 201, 255: 422, 9000: 422} {
		const domain = "@example.com"
		email := random.String()[:length-len(domain)] + domain
		resp := request(t, routes, "POST", "/register", fmt.Sprintf(`{"email":%q,"password":"long enough"}`, email))
		if resp.StatusCode != want {
			t.Errorf("%d characters: status %d, want %d", length, resp.StatusCode, want)
		}
	}
}
```

```
--- FAIL: TestLongestEmail (1.39s)
    limits_test.go:37: 255 characters: status 201, want 422
    limits_test.go:37: 9000 characters: status 500, want 422
```

A real bug. The email is in an index, and an entry in an index can't be larger than a few kilobytes. We've had this bug since Phase 6. In **`shopapi/auth.go`**, in `Register`, after the first check of the email:

```go
	bad.check(len(email) <= 254, "email", "is too long") // the longest that mail servers accept
```

For the prices, `FuzzCreateProduct` has the extremes as **seeds**. Seeds also run in every normal `go test`. Note that there are two of them, with **one** large number each. My first version had both numbers in one seed. Then the stock alone was enough to refuse the product, and a missing price limit went unnoticed.

### **All together**

```
$ go test -tags integration -timeout 60s ./shopapi
ok  	example.com/shop/shopapi	1.974s
```

### **What did we practice?**

- **The benchmark led to a security fix.** Nobody complained that the shop was slow. "What does the worst request cost?" is a question worth asking
- **`BenchmarkHugeOrder` checks the status.** Otherwise a mistake in the JSON would look like a wonderful improvement
- **`FuzzCreateProduct` allows two results:** refused, or saved exactly as sent. Anything else is a bug, including a silent change
- **It cleans up after itself** with DELETE. The next input may have the same ID
- **Every worker has its own database.** When fuzzing, Go starts several processes, and each one runs `TestMain` and `newDB`
- **We don't fuzz the registration.** `bcrypt` takes hundreds of milliseconds. Fuzzing needs thousands of tries per second

## **6. When should you use them?**

- **Fuzzing:** wherever text from strangers is read: parsers, file formats, URLs. Run it for a minute now and then, not on every save. The files it finds then run always
- **Benchmarks:** if you have a reason. Something is slow, or a stranger decides how large the input is. **Where** a slow program spends its time is a question for the profiler (Lesson 58)
- **Don't** fail your CI because a benchmark is 5% slower. Computers in the cloud are far too noisy for that

## **7. Common mistakes**

| Mistake                                       | Fix |
| --------------------------------------------- | --- |
| `for i := 0; i < b.N; i++` in new code        | `for b.Loop()` |
| Comparing two single runs                     | `-count=10` and `benchstat` |
| Numbers from two different computers          | The same one, right after each other |
| Measuring only small inputs                   | Normal and worst case |
| Optimising without a reason                   | Simple code first |
| Forgetting `-run '^$'`                        | Otherwise all tests run, too |
| A fuzz test that computes the expected answer | Check a property |
| `t.Skip()` for almost everything              | Better seeds, or build the input from its parts |
| Deleting `testdata/fuzz/`                     | Commit it |
| Several extreme values in one seed            | One at a time |
| Believing "PASS" after 10 seconds             | Bring back an old bug, and see if it's found |

## **8. Practice exercises**

### **Exercise 1 — Two solutions agree**

Write `FuzzDup`: `Nested` and `Map` must always give the same answer. A fuzz test can't take a `[]string`. How do you make a list out of one string?

### **Exercise 2 — Very small screens**

`FuzzText` skips `max < 3`. Remove that. What happens? What **should** `Text("Mouse", 2)` return? Decide, and change the function and the test.

### **Exercise 3 — Building text**

Join 1000 names with commas, in three ways: `+=`, `strings.Builder` and `strings.Join`. Measure time and allocations with 10 and 1000 names, and compare with `benchstat -col`.

### **Exercise 4 — Orders under fire**

Write `FuzzOrder(productID string, quantity int, key string)` with the real store. What must be true for the stock before and after? Don't forget to reset it.

### **Exercise 5 — Where is the limit?**

Find out from which length on two loops lose against the map. Is it the same for longer IDs? And if the duplicate is right at the beginning?

### **Exercise 6 — Find the problems**

```go
func BenchmarkSort(b *testing.B) {
	names := loadNames("names.txt")
	for i := 0; i < b.N; i++ {
		slices.Sort(names)
	}
}

func FuzzPrice(f *testing.F) {
	f.Fuzz(func(t *testing.T, text string) {
		got, err := parsePrice(text)
		want, _ := strconv.Atoi(text)
		if err != nil {
			t.Skip()
		}
		if got != want {
			t.Error("wrong price")
		}
	})
}
```

There are at least five. What does the first one really measure?

### **Bonus — The whole API**

Write a fuzz test with `method`, `path` and `body` as strings, against the shop with fakes. There, Go can try tens of thousands of requests per second. Careful: `httptest.NewRequest` panics if the URL isn't valid. What's the property? And which bugs can this test never find?

## **Phase 7 progress**

**Testing + Project Structure**

# **5/7**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP ✅
- 50\. Fakes & Mocks via Interfaces ✅
- 51\. Integration Tests ✅
- 52\. Benchmarks & Fuzzing ✅
- 53\. Project Layout & Dependency Injection
- 54\. Tooling + Phase 7 capstone

Next lesson — **Lesson 53: Project Layout & Dependency Injection**: `shopapi` now has more than 30 files in one folder. You'll split it into packages with `cmd/` and `internal/`, and find out which parts really depend on each other. Your tests will tell you if anything breaks.
