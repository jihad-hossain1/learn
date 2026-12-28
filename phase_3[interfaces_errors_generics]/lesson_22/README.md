# **Phase 3 — Interfaces, Error Handling & Generics**

## **Lesson 22: Standard Interfaces — `io.Reader` / `io.Writer`**

Phase 3

Lesson 22 of 26 (Phase 3: 3 of 7)

Intermediate

These are the two most important interfaces in Go:

```go
type Reader interface {
	Read(p []byte) (n int, err error)
}

type Writer interface {
	Write(p []byte) (n int, err error)
}
```

One method each. Yet files, network connections, HTTP request and response bodies, in-memory buffers, gzip compressors, SHA-256 hashers, `os.Stdin` and `os.Stdout` all implement one or both. A function you write once, for an `io.Writer`, works with **every one of them**.

You've been using them since Phase 2 without knowing:

- `fmt.Fprintln(os.Stderr, ...)` (Lesson 19): `Fprintln` takes an `io.Writer`
- `bufio.NewScanner(file)` and `bufio.NewScanner(os.Stdin)` (Lessons 15, 19): it takes an `io.Reader`
- `tabwriter.NewWriter(os.Stdout, ...)` and `csv.NewWriter(out)`: both wrap an `io.Writer`
- `run(args []string, out io.Writer)` in the `inv` capstone

Node.js comparison:

| Node.js                                    | Go                                    |
| ------------------------------------------ | ------------------------------------- |
| `Readable` stream                          | `io.Reader`                           |
| `Writable` stream                          | `io.Writer`                           |
| `readable.pipe(writable)`                  | `io.Copy(dst, src)`                   |
| `stream.pipeline(src, zlib.createGzip(), dst)` | `gzip.NewWriter(dst)`, then write to it |
| `Buffer`                                   | `[]byte`, `bytes.Buffer`              |
| `fs.readFileSync` (whole file)             | `os.ReadFile` / `io.ReadAll`          |

The big difference: Node streams use events and callbacks. Go readers and writers are plain method calls, and the code reads top to bottom.

### **What you'll learn**

- `io.Writer`: writing one function that works with stdout, files, buffers and more
- Writing your own `io.Writer`
- `io.Reader`: the `Read` contract and `io.EOF`
- The helpers that do the reading for you: `io.ReadAll`, `io.Copy`, `bufio.Scanner`, `io.LimitReader`
- Writing your own `io.Reader`, wrapping another one
- Composing: `io.MultiWriter`, `io.TeeReader`, `io.MultiReader`
- Compression and hashing as readers/writers
- `bufio.Writer`, `io.Closer`, and why `Close` errors matter when writing

## **1. `io.Writer` — write once, output anywhere**

```go
type Product struct {
	Name  string
	Price int
}

func writeReport(w io.Writer, products []Product) error {
	total := 0
	for _, p := range products {
		if _, err := fmt.Fprintf(w, "%-10s %6d\n", p.Name, p.Price); err != nil {
			return err
		}
		total += p.Price
	}
	_, err := fmt.Fprintf(w, "%-10s %6d\n", "TOTAL", total)
	return err
}
```

`writeReport` doesn't know **where** the report goes. The caller decides:

```go
products := []Product{{"Laptop", 75000}, {"Mouse", 800}, {"Desk", 12000}}

// 1. The terminal
writeReport(os.Stdout, products)

// 2. A file (*os.File is an io.Writer)
f, _ := os.Create("report.txt")
writeReport(f, products)
f.Close()

// 3. Memory: bytes.Buffer
var buf bytes.Buffer
writeReport(&buf, products)
fmt.Println(strings.Contains(buf.String(), "TOTAL       87800")) // true

// 4. Memory: strings.Builder
var sb strings.Builder
writeReport(&sb, products)
```

```
Laptop      75000
Mouse         800
Desk        12000
TOTAL       87800
```

Option 3 is how you'll **test** output in Phase 7: write into a `bytes.Buffer`, then check its contents. No terminal, no files.

Notice `&buf` and `&sb`: their `Write` methods have **pointer receivers** (Lesson 20), so only the pointer is an `io.Writer`.

### **The `Write` contract**

```go
Write(p []byte) (n int, err error)
```

- Write the bytes in `p`, and return how many were written (`n`)
- If `n < len(p)`, `err` **must** be non-nil
- Don't keep `p` after returning: the caller may reuse it
- **Writes can fail**: a full disk, a closed network connection. Always check the error, which `writeReport` does

```go
type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) { return 0, errors.New("disk full") }

fmt.Println(writeReport(failingWriter{}, products)) // disk full
```

## **2. Writing your own `io.Writer`**

Any type with a matching `Write` method is a writer. This one counts bytes and lines, then passes the data on to another writer:

```go
type CountingWriter struct {
	W     io.Writer // where the data really goes
	Bytes int
	Lines int
}

func (c *CountingWriter) Write(p []byte) (int, error) {
	n, err := c.W.Write(p)
	c.Bytes += n
	c.Lines += bytes.Count(p[:n], []byte("\n"))
	return n, err
}
```

```go
cw := &CountingWriter{W: io.Discard}
writeReport(cw, products)
fmt.Println(cw.Bytes, cw.Lines) // 72 4
```

- `io.Discard` is a writer that throws everything away, like `/dev/null`. It's handy when you only want the side effect (here, counting)
- `CountingWriter` **wraps** another writer. That's the decorator pattern from Lessons 17, 20 and 21, and the standard library is full of these wrappers (Section 6)
- Pointer receiver, because `Write` changes the counters

## **3. `io.Reader` — the `Read` contract**

```go
Read(p []byte) (n int, err error)
```

The caller gives a buffer `p`. `Read`:

- puts **up to** `len(p)` bytes into `p` and returns how many (`n`). It may return **fewer** than `len(p)` even when more data is coming
- returns `io.EOF` ("end of file") when there is nothing more to read
- **may return data and an error at the same time** (`n > 0` and `err != nil`)

Here is a raw `Read` loop with a tiny 8-byte buffer, to see the contract in action:

```go
r := strings.NewReader("Hello, Go readers!") // a string as an io.Reader
chunk := make([]byte, 8)

for {
	n, err := r.Read(chunk)
	if n > 0 {
		fmt.Printf("got %d bytes: %q\n", n, chunk[:n]) // use the data FIRST
	}
	if err == io.EOF {
		fmt.Println("done")
		break
	}
	if err != nil {
		fmt.Println("error:", err)
		break
	}
}
```

```
got 8 bytes: "Hello, G"
got 8 bytes: "o reader"
got 2 bytes: "s!"
done
```

Two rules this loop follows, which every reader loop must follow:

1. **Use `chunk[:n]`, never all of `chunk`.** In the last round only 2 bytes are new; the other 6 are left over from before
2. **Handle the `n` bytes before looking at `err`**, because data and `io.EOF` can come together

`io.EOF` is **not a failure**. It's the normal "finished" signal. That's why it gets its own check before `err != nil`.

You will rarely write this loop yourself. The helpers in the next section do it correctly for you.

## **4. Helpers that read for you**

| Helper                          | What it does                                    |
| ------------------------------- | ----------------------------------------------- |
| `io.ReadAll(r)`                 | Reads everything into a `[]byte`               |
| `io.Copy(dst, src)`             | Streams from a reader to a writer, in chunks; returns bytes copied |
| `bufio.NewScanner(r)`           | Reads line by line (Lesson 15)                  |
| `json.NewDecoder(r)`            | Decodes JSON as it streams in (Lesson 14)       |
| `io.LimitReader(r, n)`          | A reader that stops after `n` bytes             |

```go
all, _ := io.ReadAll(strings.NewReader("read everything"))
fmt.Println(string(all)) // read everything

n, _ := io.Copy(os.Stdout, strings.NewReader("copied to stdout\n"))
fmt.Println(n) // copied to stdout, then 17

limited, _ := io.ReadAll(io.LimitReader(strings.NewReader("0123456789"), 4))
fmt.Println(string(limited)) // 0123

sc := bufio.NewScanner(strings.NewReader("line one\nline two\n"))
for sc.Scan() {
	fmt.Println(">", sc.Text())
}
// > line one
// > line two
```

### **`io.ReadAll` vs `io.Copy`**

`io.ReadAll` loads **everything into memory**. That's fine for a small config file, and dangerous for a 5 GB upload or an untrusted HTTP body. `io.Copy` moves data through a small buffer (32 KB), so memory stays small however big the data is.

**Rule:** for big or untrusted input, stream it (`io.Copy`, `Scanner`, `json.Decoder`), or cap it first with `io.LimitReader`. In Phase 5 you'll use `http.MaxBytesReader` for the same reason.

## **5. Writing your own `io.Reader`**

A reader can wrap another reader and change the data as it flows. This one keeps only letters and spaces:

```go
type lettersOnly struct {
	r io.Reader
}

func (l lettersOnly) Read(p []byte) (int, error) {
	n, err := l.r.Read(p) // read from the inner reader into p
	kept := 0
	for _, b := range p[:n] {
		if unicode.IsLetter(rune(b)) || b == ' ' {
			p[kept] = b // move kept bytes to the front
			kept++
		}
	}
	return kept, err
}
```

```go
clean, _ := io.ReadAll(lettersOnly{strings.NewReader("H3ll0 W0rld! 2026 Go#Lang")})
fmt.Printf("%q\n", clean) // "Hll Wrld  GoLang"
```

`io.ReadAll` doesn't know about `lettersOnly`. It just calls `Read` until `io.EOF`. Because `lettersOnly` passes the inner `err` through unchanged, `io.EOF` reaches `ReadAll` correctly.

(This simple version works byte by byte, so it only handles ASCII letters. Multi-byte UTF-8 characters, Lesson 11, would need more care.)

## **6. Composing readers and writers**

This is where the design pays off. The standard library has small pieces that **combine**.

### **A. `io.MultiWriter` — one write, many places**

```go
var copy1 bytes.Buffer
hasher := sha256.New() // a hash is an io.Writer too!

multi := io.MultiWriter(os.Stdout, &copy1, hasher)
fmt.Fprintln(multi, "one write, three places")

fmt.Printf("buffer: %q\n", copy1.String())
fmt.Printf("sha256: %x\n", hasher.Sum(nil)[:8])
```

```
one write, three places
buffer: "one write, three places\n"
sha256: 7a399afd7b15a125
```

Like the Unix `tee` command. Use it for "write the file **and** compute its checksum" or "log to the terminal **and** a file".

### **B. `io.TeeReader` — see the data as it's read**

```go
var seen bytes.Buffer
tee := io.TeeReader(strings.NewReader("data flowing through"), &seen)

io.Copy(io.Discard, tee)        // whoever reads from tee...
fmt.Println("tee saw:", seen.String()) // ...also fills seen
// tee saw: data flowing through
```

Use it to hash or log data **while** another part of the program reads it, without reading it twice.

### **C. `io.MultiReader` — several readers, one after another**

```go
mr := io.MultiReader(
	strings.NewReader("header\n"),
	strings.NewReader("body\n"),
	strings.NewReader("footer\n"),
)
io.Copy(os.Stdout, mr)
```

```
header
body
footer
```

### **D. Compression: `gzip.Writer` and `gzip.Reader`**

`gzip.NewWriter(w)` returns a **writer**: what you write into it comes out compressed into `w`. `gzip.NewReader(r)` returns a **reader**: it reads compressed data from `r` and gives you the original.

```go
var compressed bytes.Buffer
zw := gzip.NewWriter(&compressed)
text := strings.Repeat("Laptop,75000\n", 1000)
io.WriteString(zw, text)
zw.Close() // REQUIRED: writes the last compressed block and the gzip footer

fmt.Println(len(text), "→", compressed.Len()) // 13000 → 82

zr, _ := gzip.NewReader(&compressed)
back, _ := io.ReadAll(zr)
fmt.Println(len(back), string(back) == text) // 13000 true
```

Notice `&compressed` is used as a **writer** first, then as a **reader**: `*bytes.Buffer` is both.

### **The family of interfaces**

The `io` package builds bigger interfaces by embedding (Lesson 21):

| Interface           | Methods                    | Example types |
| ------------------- | -------------------------- | ------------- |
| `io.Reader`         | `Read`                     | `*strings.Reader`, `*bytes.Buffer`, `*os.File`, `*gzip.Reader`, HTTP request body |
| `io.Writer`         | `Write`                    | `*os.File`, `*bytes.Buffer`, `*strings.Builder`, `*gzip.Writer`, hashes, `http.ResponseWriter` |
| `io.Closer`         | `Close() error`            | files, network connections, gzip reader/writer |
| `io.ReadWriter`     | `Read` + `Write`           | `*bytes.Buffer`, network connections |
| `io.ReadCloser`     | `Read` + `Close`           | HTTP response body (you must close it, Phase 5) |
| `io.WriteCloser`    | `Write` + `Close`          | `*gzip.Writer` |
| `io.ReadWriteCloser`| all three                  | `*os.File` |

You can check any of these at compile time (Lesson 20):

```go
var _ io.ReadWriteCloser = (*os.File)(nil)
var _ io.Writer = sha256.New()
```

## **7. `bufio.Writer` — fewer, bigger writes**

Each `Write` to a file or network connection is a system call, which is slow if you write many tiny pieces. `bufio.Writer` collects them in memory and writes in big blocks:

```go
bw := bufio.NewWriter(os.Stdout)
fmt.Fprintln(bw, "buffered line 1")
fmt.Fprintln(bw, "buffered line 2")
fmt.Println("(printed directly, before Flush)")
bw.Flush()
```

```
(printed directly, before Flush)
buffered line 1
buffered line 2
```

The buffered lines appear only at `Flush()`. **Forget `Flush` and the last data is lost.** It's the same rule as `tabwriter` (Lesson 19) and `gzip.Writer.Close` above: wrappers that hold data back must be flushed or closed.

## **8. Closing: `io.Closer`**

Things that hold an operating-system resource (files, connections) must be closed. For files you only **read**, `defer f.Close()` is enough (Lesson 15).

For files you **write**, `Close` can be the moment an error appears: the operating system may only report "disk full" when the last data is flushed. So check it:

```go
f, err := os.Create(path)
if err != nil {
	return err
}
// ... write to f ...
if err := f.Close(); err != nil {
	return err // the file may be incomplete!
}
```

Close **in order, inside out**: close the `gzip.Writer` (it flushes into the file) **before** closing the file. The project below does exactly that.

## **9. Practical project — Compressed backup with checksum**

Back up a product list to a compressed file, and restore it safely:

- **Backup**: products → JSON lines → gzip → file, and at the same time → SHA-256 checksum and byte counter
- **Restore**: file → (hash it while reading) → gunzip → JSON decoder → products, then verify the checksum

Both functions take an `io.Writer` / `io.Reader`, so the **same code** works with a file on disk and with a `bytes.Buffer` in memory.

```
Backup:   products → json.Encoder → gzip.Writer → MultiWriter ─┬→ dst (file / buffer)
                                                               ├→ sha256
                                                               └→ counter

Restore:  src → TeeReader ─┬→ gzip.Reader → json.Decoder → products
                           └→ sha256  (compare with saved checksum)
```

```go
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type Product struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Price int    `json:"price"`
	Stock int    `json:"stock"`
}

// countingWriter counts the bytes that pass through it.
type countingWriter struct {
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

// Backup writes products as gzip-compressed JSON lines to dst.
// It returns the SHA-256 checksum and size of the compressed bytes.
//
//	products → json.Encoder → gzip.Writer → MultiWriter ─┬→ dst
//	                                                     ├→ sha256
//	                                                     └→ counter
func Backup(dst io.Writer, products []Product) (checksum string, size int64, err error) {
	hasher := sha256.New()
	counter := &countingWriter{}
	out := io.MultiWriter(dst, hasher, counter)

	zw := gzip.NewWriter(out)
	enc := json.NewEncoder(zw)
	for _, p := range products {
		if err := enc.Encode(p); err != nil { // one JSON object per line
			return "", 0, fmt.Errorf("encode product %d: %w", p.ID, err)
		}
	}
	// Close flushes the last compressed bytes. Skipping it = a broken file.
	if err := zw.Close(); err != nil {
		return "", 0, fmt.Errorf("finish gzip: %w", err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), counter.n, nil
}

// Restore reads a backup from src and checks it against the expected checksum.
//
//	src → TeeReader ─┬→ gzip.Reader → json.Decoder → products
//	                 └→ sha256
func Restore(src io.Reader, wantChecksum string) ([]Product, error) {
	hasher := sha256.New()
	tee := io.TeeReader(src, hasher) // everything read from src is also hashed

	zr, err := gzip.NewReader(tee)
	if err != nil {
		return nil, fmt.Errorf("not a gzip backup: %w", err)
	}
	defer zr.Close()

	var products []Product
	dec := json.NewDecoder(zr)
	for {
		var p Product
		err := dec.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode product %d: %w", len(products)+1, err)
		}
		products = append(products, p)
	}

	// Make sure every byte went through the hasher, then compare.
	if _, err := io.Copy(io.Discard, tee); err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != wantChecksum {
		return nil, fmt.Errorf("checksum mismatch: file is corrupted or changed")
	}
	return products, nil
}

// backupToFile shows the "real" use: same Backup function, a file as destination.
func backupToFile(path string, products []Product) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	sum, size, err := Backup(f, products)
	if err != nil {
		f.Close()
		return err
	}
	// For files you WRITE, Close can fail (disk full): check it.
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("wrote %s: %d bytes, sha256 %s…\n", path, size, sum[:16])
	return os.WriteFile(path+".sha256", []byte(sum+"\n"), 0o644)
}

func restoreFromFile(path string) ([]Product, error) {
	sumBytes, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Restore(f, strings.TrimSpace(string(sumBytes)))
}

func main() {
	var products []Product
	for i := 1; i <= 500; i++ {
		products = append(products, Product{ID: i, Name: fmt.Sprintf("Product %03d", i), Price: 100 * i, Stock: i % 17})
	}

	// 1. In memory: a bytes.Buffer is both an io.Writer and an io.Reader.
	var buf bytes.Buffer
	sum, size, err := Backup(&buf, products)
	if err != nil {
		fmt.Println("backup failed:", err)
		return
	}
	plain, _ := json.Marshal(products)
	fmt.Printf("in memory: %d products, %d bytes of JSON → %d bytes compressed\n", len(products), len(plain), size)

	restored, err := Restore(&buf, sum)
	fmt.Println("restored:", len(restored), "products, error:", err)

	// 2. On disk: exactly the same functions.
	if err := backupToFile("backup.jsonl.gz", products); err != nil {
		fmt.Println("backup failed:", err)
		return
	}
	restored, err = restoreFromFile("backup.jsonl.gz")
	fmt.Println("from file:", len(restored), "products, last:", restored[len(restored)-1].Name, "error:", err)

	original, _ := os.ReadFile("backup.jsonl.gz")

	// 3. Change a byte gzip ignores (the timestamp in the header).
	//    The data still decodes fine — only the checksum notices.
	tampered := bytes.Clone(original)
	tampered[4] = 0x42
	os.WriteFile("backup.jsonl.gz", tampered, 0o644)
	_, err = restoreFromFile("backup.jsonl.gz")
	fmt.Println("tampered file:", err)

	// 4. Damage a byte in the middle of the compressed data.
	damaged := bytes.Clone(original)
	damaged[len(damaged)/2] ^= 0xFF
	os.WriteFile("backup.jsonl.gz", damaged, 0o644)
	_, err = restoreFromFile("backup.jsonl.gz")
	fmt.Println("damaged file:", err)

	// 5. Not a backup at all.
	_, err = Restore(strings.NewReader("hello"), sum)
	fmt.Println("wrong input:", err)
}
```

### **Run the project**

```
go run .
```

Output:

```
in memory: 500 products, 27988 bytes of JSON → 4320 bytes compressed
restored: 500 products, error: <nil>
wrote backup.jsonl.gz: 4320 bytes, sha256 0ce0e6b0e1e73a95…
from file: 500 products, last: Product 500 error: <nil>
tampered file: checksum mismatch: file is corrupted or changed
damaged file: decode product 237: invalid character '{' after object key:value pair
wrong input: not a gzip backup: unexpected EOF
```

Two files are created: `backup.jsonl.gz` (4320 bytes) and `backup.jsonl.gz.sha256`.

### **What did we practice?**

- **`Backup` and `Restore` never mention files.** Step 1 runs them on a `bytes.Buffer`, step 2 on real files: same functions
- **Writer chain**: `json.Encoder` writes into `gzip.Writer`, which writes into `MultiWriter`, which writes into three places. Each piece only knows "I have an `io.Writer`"
- **Reader chain**: `TeeReader` hashes every byte that `gzip.Reader` pulls from the file
- **JSON lines** (one JSON object per line, from `enc.Encode`) can be decoded one at a time with `dec.Decode`. A huge backup never has to fit in memory at once
- `countingWriter` is a **custom writer** used to measure the compressed size
- **`zw.Close()` is checked**, and called before the file's `Close`, which is also checked (Section 8)
- **Two different kinds of damage, two different detectors**:
  - "tampered": a header byte that gzip ignores was changed. The data still decodes perfectly, and only the **checksum** notices
  - "damaged": a byte in the compressed data was changed. Decoding breaks first, and the error says which product failed
- `io.Copy(io.Discard, tee)` after decoding makes sure **every** byte was hashed, even trailing bytes the decoder didn't need
- 27,988 bytes of JSON → 4,320 bytes compressed: repetitive data compresses well

## **10. Common mistakes**

| Mistake                                                  | Fix |
| -------------------------------------------------------- | --- |
| Using `buf` instead of `buf[:n]` after `Read`            | Only the first `n` bytes are new |
| Checking `err` before using the `n` bytes                | Handle data first: `Read` can return data **and** `io.EOF` |
| Treating `io.EOF` as a failure                           | It means "finished"; check it before `err != nil` |
| `io.ReadAll` on huge or untrusted input                  | Stream with `io.Copy` / `Scanner` / `Decoder`, or use `io.LimitReader` |
| Forgetting `Flush()` (bufio, tabwriter) or `Close()` (gzip) | Data is lost; always flush/close wrappers |
| Closing the file before the gzip writer                  | Close inside out: gzip first, then the file |
| Ignoring the error from `Close()` on a written file      | Check it, because the data may be incomplete |
| Passing `buf` instead of `&buf` (`bytes.Buffer`)         | Its methods have pointer receivers |
| A custom `Write` that returns `n < len(p)` with a nil error | Return an error whenever `n < len(p)` |
| A custom reader that swallows `io.EOF`                   | Pass the inner reader's `err` through |

## **11. Practice exercises**

### **Exercise 1 — Report to anywhere**

Take the `inv` summary (or any report you've written) and make it a function `writeSummary(w io.Writer, ...) error`. Call it with `os.Stdout`, a file, and a `bytes.Buffer`. Then check the buffer's content with `strings.Contains`, like a test would.

### **Exercise 2 — Prefix writer**

Write `type PrefixWriter struct { W io.Writer; Prefix string }` that adds `Prefix` at the start of **every line**, e.g. `[2026-12-28 10:00] `. Careful: one `Write` call may contain several lines, or half a line. Test it with `fmt.Fprint(pw, "a\nb\nc")` followed by `fmt.Fprint(pw, "d\n")`.

### **Exercise 3 — Upper-case reader**

Write `upperReader{r io.Reader}` that turns ASCII letters into upper case as they're read. Use it with `io.Copy(os.Stdout, upperReader{os.Stdin})` and pipe a file into it: `cat notes.txt | go run .`

### **Exercise 4 — `wc` with readers**

Rewrite Lesson 19's `wc` exercise so the counting function takes an `io.Reader`. Then use `io.MultiReader` to count several files as one stream, and `io.LimitReader` to add a `-max-bytes` flag.

### **Exercise 5 — File checksum tool**

Write `sum FILE...` that prints the SHA-256 of each file, like `sha256sum`. Use `io.Copy(hasher, file)`, not `os.ReadFile`, so it works on files bigger than your RAM. Compare your output with the real `sha256sum` command.

### **Exercise 6 — Byte-progress reader**

Write `progressReader{r io.Reader; total int64; read int64}` that prints `"copied 40%"` style progress (every 10%) to **stderr** while it's read. Use it with `io.Copy` to copy a large file.

### **Bonus — Extend the backup tool**

1. Add a `Verify(src io.Reader, checksum string) (count int, err error)` that checks a backup **without** keeping the products in memory (decode into one reusable variable and count)
2. Make `Backup` take an `io.Writer` for **progress messages** too (pass `os.Stderr`, or `io.Discard` to keep it quiet)
3. Add `inv backup` and `inv restore` commands to your Lesson 19 capstone using these functions

## **Phase 3 progress**

**Interfaces, Error Handling & Generics**

# **3/7**

- 20\. Interfaces Basics ✅
- 21\. `any`, Type Assertions & Type Switches ✅
- 22\. Standard Interfaces: `io.Reader` / `io.Writer` ✅
- 23\. Errors as Values
- 24\. Defer, Panic & Recover
- 25\. Generics
- 26\. Interface Design + Phase 3 capstone

Next lesson — **Lesson 23: Errors as Values**: `error` is just an interface. You'll learn `errors.New` and `fmt.Errorf`, wrapping with `%w` (finally explained properly), `errors.Is` and `errors.As`, sentinel errors vs custom error types, and `errors.Join`.
