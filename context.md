# learn 'Go' Programming language basic to advance, phase by phase and lesson by lesson .

Target: Go 1.25+ (use modern features: `for range n`, Go 1.22 loop-variable semantics,
`slices`/`maps`/`cmp`, `min`/`max`/`clear`, Go 1.22 `ServeMux` routing, `log/slog`,
`wg.Go`, `b.Loop`). Labs that need services (PostgreSQL, Redis) run in **Podman**.

Lesson format: `phase_N[name]/lesson_X/` → `README.md` + `main.go` + `go.mod`,
ending with practice exercises. Every phase ends with a **capstone project** that
reuses the earlier phases, so knowledge stacks instead of being forgotten.

Legend: ✅ done · ⭐ added (gap found in review) · ◐ optional / awareness only

---

## Phase 1 ─ Go Fundamentals ✅
1. Introduction to Go ✅
2. Variables, Constants & Data Types ✅
3. Operators and Expressions ✅
4. Input and Output ✅
5. Control Flow ✅
6. Functions ✅
7. Arrays and Slices ✅
8. Maps ✅
9. Pointers ✅
10. Structs and Methods ✅

## Phase 2 ─ Go Core Concepts ✅
11. Strings and Runes ✅
12. Packages and Modules ✅
13. Go Standard Library ✅
14. Working with JSON ✅
15. File Handling ✅
16. ⭐ Custom Types, Type Conversion & Enums ✅
    - `type Status int` vs alias `type X = Y`, methods on non-struct types
    - `iota` enums + `String()` method, explicit conversions, overflow/truncation
17. ⭐ Closures & Function Types ✅
    - closures capturing state (counters, generators), function types as strategies
    - Go 1.22 per-iteration loop variables, `for i := range 10`
    - labeled `break` / `continue` for nested loops
18. ⭐ Slices & Maps Deep Dive ✅
    - slice header, sharing/aliasing bug with `append`, full slice expr `s[a:b:c]`
    - `slices` (Sort, SortFunc, Contains, Index, BinarySearch), `maps` (Keys, Clone), `cmp`
    - `min`, `max`, `clear`; sets with `map[T]struct{}`; struct as map key; random map order
19. ⭐ Building CLI Tools ✅
    - `os.Args`, `flag` package, subcommands, stdin/stdout/stderr, exit codes
    - **Phase 2 capstone:** inventory CLI (`add`, `list`, `search`, `export`) saving to a JSON file

> Moved out of Phase 2: "Interfaces", "Generics", "Defer/Panic/Recover" → Phase 3
> (interfaces must come before generics and errors; avoids teaching interfaces twice).

## Phase 3 ─ Interfaces, Error Handling & Generics ✅
20. Interfaces Basics — implicit satisfaction, polymorphism, method sets (value vs pointer receiver) ✅
21. `any`, Type Assertions & Type Switches — embedding interfaces, `fmt.Stringer`, the nil-interface gotcha ✅
22. ⭐ Standard Interfaces: `io.Reader` / `io.Writer` — `io.Copy`, `bufio`, `strings.NewReader`, composing readers ✅
23. Errors as Values — `errors.New`, `fmt.Errorf("%w")`, `errors.Is` / `errors.As`, sentinel vs custom error types, `errors.Join` ✅
24. Defer, Panic & Recover — defer order, argument evaluation, when panic is acceptable, recover in servers ✅
25. Generics — type parameters, constraints, `~T`, `comparable`, `cmp.Ordered`, generic types (Stack, Cache), when *not* to use them ✅
26. ⭐ Interface Design — "accept interfaces, return structs", small interfaces, define at the consumer ✅
    - **Phase 3 capstone:** refactor the inventory CLI behind a `Store` interface (memory + JSON-file implementations) with proper error wrapping

## Phase 4 ─ Concurrency ✅
27. Goroutines — what they are, scheduler basics (G/M/P, light), `GOMAXPROCS` ✅
28. Synchronization — `sync.WaitGroup` (+ `wg.Go`), `Mutex`, `RWMutex`, `Once`, `sync/atomic`, `go run -race` ✅
29. Channels — unbuffered vs buffered, close, `range`, directional channels, ownership rules ✅
30. `select` — timeouts, `time.After`, `time.Ticker`, nil channels, non-blocking send/receive ✅
31. `context` — cancellation, deadlines, propagation, values (sparingly) ✅
32. Concurrency Patterns — worker pool, pipeline, fan-out/fan-in, `errgroup`, semaphore ✅
33. ⭐ Concurrency Bugs — deadlocks, goroutine leaks, data races, how to find them ✅
    - **Phase 4 capstone:** concurrent URL health checker (worker pool + context timeout + results summary)

## Phase 5 ─ HTTP / REST API ✅
34. HTTP Fundamentals & `http.Client` — methods, status codes, headers, client timeouts (never use the default client without one) ✅
35. `net/http` Server — handlers, Go 1.22 `ServeMux` routing (`GET /products/{id}`, `r.PathValue`) ✅
36. JSON APIs Done Right — decode with `MaxBytesReader` + `DisallowUnknownFields`, validation, consistent error responses ✅
37. Middleware — logging, panic recovery, request ID, CORS, chaining ✅
38. Authentication — bcrypt password hashing, sessions vs JWT, auth middleware ✅
39. ⭐ Server Hardening — `http.Server` timeouts, graceful shutdown, request `context` ✅
40. ◐ Routers & Frameworks — chi / gin / echo compared; when the stdlib is enough (usually) ✅
    - **Phase 5 capstone:** Product/Order REST API (in-memory store from Phase 3)

## Phase 6 ─ Database + SQL ✅
41. `database/sql` + PostgreSQL (pgx driver, Podman container) — `Query`, `QueryRow`, `Exec`, scanning, NULL handling ✅
42. Connection Pool, Context & Safety — pool settings, timeouts, placeholders vs SQL injection ✅
43. Transactions — `BeginTx`, commit/rollback pattern, isolation levels in practice ✅
44. Migrations — goose or golang-migrate, up/down, migrations in CI ✅
45. ⭐ sqlc — type-safe Go generated from SQL (recommended default) ✅
46. ◐ GORM — what it gives, what it hides, trade-offs (overview, not a deep dive) ✅
47. Repository Layer — wiring the DB into the HTTP API, pagination, filtering ✅
    - ◐ Redis caching (cache-aside) — optional extra
    - **Phase 6 capstone:** the Phase 5 API on PostgreSQL

## Phase 7 ─ Testing + Project Structure ✅
48. `testing` Basics — table-driven tests, subtests, `t.Helper`, `t.Cleanup`, coverage ✅
49. Testing HTTP — `httptest.NewRecorder`, `httptest.NewServer` ✅
50. Fakes & Mocks via Interfaces — hand-written fakes first, testify optional ✅
51. ⭐ Integration Tests — real PostgreSQL (Podman / testcontainers-go), build tags ✅
52. Benchmarks & Fuzzing — `b.Loop`, `benchstat`, `go test -fuzz` ✅
53. Project Layout & Dependency Injection — `cmd/`, `internal/`, constructors, config struct ✅
54. ⭐ Tooling — gofmt/goimports, `go vet`, staticcheck / golangci-lint, Makefile, `go generate` ✅
    - **Phase 7 capstone:** API with ≥ 80% coverage on services + integration tests

## Phase 8 ─ Production Go
55. Structured Logging — `log/slog`, levels, JSON handler, request-scoped attributes ✅
56. Configuration & Secrets — env vars, 12-factor, validation at startup
57. Observability — health/readiness endpoints, Prometheus metrics, OpenTelemetry tracing
58. Profiling — `net/http/pprof`, CPU/heap profiles, `runtime/trace`
59. Containerizing — multi-stage Containerfile, `CGO_ENABLED=0`, distroless/scratch, Podman, cross-compiling
60. ⭐ CI/CD — GitHub Actions: lint, test `-race`, `govulncheck`, build image
61. ⭐ Resilience & Security — rate limiting, retries with backoff, timeouts everywhere, `os.Root`, input validation
    - **Phase 8 capstone:** deploy-ready API image with logs, metrics, health checks

## Phase 9 ─ Advanced Go
62. Memory — stack vs heap, escape analysis (`-gcflags=-m`), GC, `GOGC` / `GOMEMLIMIT`, `sync.Pool`
63. ⭐ The Go Memory Model — happens-before, atomics, why races are undefined behaviour
64. ⭐ Iterators — range-over-func, `iter.Seq` / `iter.Seq2`, `slices.Collect`, `maps.Keys`
65. Reflection & Struct Tags — build a mini validator
66. Code Generation & Build — `go generate`, build tags, `//go:embed`, `go.work` workspaces
67. gRPC + Protocol Buffers
68. Realtime — WebSockets and Server-Sent Events
69. Idiomatic Patterns — functional options, middleware chains, plugin-style interfaces
70. Performance — benchmarks-driven optimisation, PGO (profile-guided optimisation)
    - ◐ `unsafe` and cgo — awareness only (what they are, why to avoid)
    - **Final capstone:** a microservice (REST + gRPC, PostgreSQL, tests, metrics, container, CI)

---

## Review notes (2026-12-28)

What was missing from the original plan and is now added (⭐):
- **iota / enums, custom types** — used in every real Go codebase, not covered in lessons 1–15.
- **Closures, labeled break, `range` over int** — not covered; closures are needed for middleware (Phase 5).
- **Slice aliasing + `slices`/`maps`/`cmp`/`min`/`max`/`clear`** — the #1 beginner bug and the modern stdlib.
- **CLI tools (`flag`)** — gives Phase 2 a real capstone.
- **`io.Reader`/`io.Writer`** — the most important interfaces in Go; HTTP, files and JSON all use them.
- **Interface design, concurrency bugs, server hardening, sqlc, integration tests, tooling, CI, resilience,
  memory model, iterators** — the difference between "knows syntax" and "writes production Go".

What was reordered:
- Interfaces + Generics + Defer/Panic/Recover moved from Phase 2 into Phase 3 (no duplicate interface lesson;
  generics need interface constraints; panic/recover belongs with errors).

What is marked optional (◐) because it is less worth the time:
- Web frameworks (stdlib routing is enough since Go 1.22), GORM deep dives, Redis, `unsafe`, cgo.

Skipped entirely: `goto`, `fallthrough` deep dives, old `ioutil` package (deprecated).
