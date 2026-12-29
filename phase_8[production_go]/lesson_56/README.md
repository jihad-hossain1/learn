# **Phase 8 — Production Go**

## **Lesson 56: Configuration & Secrets**

Phase 8

Lesson 56 of 61 (Phase 8: 2 of 7)

Intermediate

The same program should run on your laptop, in a test and on a server. Only the settings are different: another database, another address, more or less logging. And some of these settings are passwords.

Our shop can already do most of that. But if you make a typo in a setting, nobody tells you. And if somebody writes `logger.Info("starting", "config", cfg)`, the password of the database is in the log.

| Node.js                         | Go |
| ------------------------------- | --- |
| `process.env.PORT`              | `os.Getenv("PORT")` |
| `dotenv`                        | The shell can do that, no package needed |
| `zod`, `envalid`, `convict`     | One struct, one function, `errors.Join` |
| `process.env` everywhere        | Read once, at the start |

### **What you'll learn**

- What's a setting, and what isn't
- Flags, environment variables, files: who can read what?
- Checking everything at the start, with good error messages
- A type that keeps passwords to itself, and why the obvious one doesn't
- `.env` for your laptop, files for the server
- **Project:** a shop that can tell you its settings, but not its secrets

## **1. What's a setting?**

"The Twelve-Factor App" is a well-known list of rules for programs on servers. Its third rule: **everything that differs between two installations belongs into the environment, not into the code.** The test: could you publish your code today, without giving away a password?

| A setting | Not a setting |
| --- | --- |
| Address of the database | The rule "at most 20 items per order" |
| Port, log level, time limits | The names of the tables |
| Passwords, keys | Which routes exist |

And one more thing that isn't a setting:

```go
if env == "production" { // please don't
	useJSON = true
	checkPasswords = true
}
```

Now there's code that **only runs in production**, and you've never tested it. What about a second test server: is that "production"? Use one switch for each thing instead: `SHOP_LOG_FORMAT=json`. Then you can try every combination on your laptop.

## **2. Who can read what?**

There are three ways to give a program a setting:

| | Good for | Who can see it? |
| --- | --- | --- |
| **Flag** `-addr :80` | Trying something quickly | **Everybody** on this computer |
| **Environment** `SHOP_ADDR=:80` | Normal settings | You, `root`, every program that yours starts, and `podman inspect` |
| **File** | Secrets | Whoever has the right to read the file |

You can check that yourself. Linux shows both as files:

```
$ ls -l /proc/86894/cmdline /proc/86894/environ
-r--r--r--. jihad /proc/86894/cmdline
-r--------. jihad /proc/86894/environ
```

The first one has an `r` for everybody. That's where `ps aux` gets its information. So: **never a password as a flag.** (It would also be in the history of your shell.)

The environment is acceptable, and very common. For more safety, there are files. Podman, Docker, Kubernetes and systemd can all give a program a secret as a file:

```
$ printf 'the password' | podman secret create db_password -
$ podman run --rm --secret db_password docker.io/library/postgres:18 cat /run/secrets/db_password
the password
```

`podman inspect` doesn't show it. That's why many programs have a second variable that ends in **`_FILE`**: it contains the **path**, not the secret. The official PostgreSQL image does it, and soon our shop will, too.

### **If a secret gets out**

Did you commit a password? Deleting it in the next commit doesn't help. It stays in the history, and programs search GitHub for exactly that, within minutes. There's only one thing to do: **change the password.** Immediately, and before you clean up anything.

## **3. A type for secrets**

The idea is obvious: a type of its own, whose `String` method says nothing.

**`leak/main.go`**

```go
package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
)

type Secret string

func (Secret) String() string { return "[secret]" }

type config struct {
	addr     string
	password Secret
}

func main() {
	cfg := config{"localhost:8080", "karim's password"}
	fmt.Println(cfg.password)
	fmt.Printf("%+v\n", cfg)
	fmt.Printf("%q %#v\n", cfg.password, cfg.password)
	data, _ := json.Marshal(cfg.password)
	fmt.Println(string(data))
	slog.New(slog.NewJSONHandler(os.Stdout, nil)).Info("x", "p", cfg.password)
}
```

What do you expect?

```
[secret]
{addr:localhost:8080 password:karim's password}
"[secret]" "karim's password"
"karim's password"
{"time":"2026-12-29T21:35:33.273623329+06:00","level":"INFO","msg":"x","p":"karim's password"}
```

**The password appears four times.**

- **Line 2** is the nasty one. `fmt` isn't allowed to call methods of **private** fields. So it prints what it finds. A `t.Errorf("cfg = %+v", cfg)` in a test is enough, and the password is in the log of your CI
- **`%#v`** doesn't ask `String`, but `GoString`
- **JSON** asks `MarshalText` or `MarshalJSON`
- **`slog`** asks `LogValue`. Its JSON handler doesn't ask `String` at all

So we need all of these methods. And for the private fields, we need a trick: put the text **behind a pointer**. Then `fmt` prints an address such as `0xc000012345`, and not what's there.

## **4. Check at the start**

A wrong setting should stop the program **immediately**. If the shop starts with a wrong password and only fails at the first order, you've already told everybody that the update was a success.

- **All problems at once.** Not one per attempt
- **Say what's wrong, and where:** the name of the variable, the value, and what a good one looks like
- **But never the value of a secret.** Be careful with other people's errors, too: `url.Parse` puts the whole address into its error message, **including the password**. `pgx` replaces it with `xxxxx`
- **Values that make no sense** are also mistakes. `-grace 0s` is a valid duration, but then nobody's request is finished
- **Typos in names** are the worst, because nothing happens. `SHOP_ADRR=:80` is simply ignored, and you search for an hour

## **5. Practical project — Tell me your settings**

Continue with your shop from Lesson 55, or take the finished one (`_solution/` has the result):

```
cp -r _start/. .
go get github.com/jackc/pgx/v5@v5.9.2 golang.org/x/crypto@v0.47.0 golang.org/x/text@v0.41.0 github.com/pressly/goose/v3@v3.26.0
go get -tool golang.org/x/vuln/cmd/govulncheck@v1.7.0
go mod tidy
```

The rules for our shop:

1. Every flag also exists as a variable: `-log-level` and `SHOP_LOG_LEVEL`
2. **Flag before environment before default.** The closer to your fingers, the stronger
3. Secrets have no flags. They come from the environment or from a file
4. `shopapi config` shows what's in effect, and where it comes from

### **Step 1 — The secret**

**`cmd/shopapi/secret.go`**

```go
package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// secret is a text that doesn't get into logs by accident. The text is behind
// a pointer, because fmt also looks into private fields, without asking String.
type secret struct{ text *string }

func newSecret(text string) secret { return secret{&text} }

// reveal is the only way to the text. Search for it to see who uses secrets.
func (s secret) reveal() string {
	if s.text == nil {
		return ""
	}
	return *s.text
}

func (s secret) isSet() bool { return s.reveal() != "" }

func (s secret) String() string {
	if s.isSet() {
		return "[set]"
	}
	return "[not set]"
}

func (s secret) GoString() string             { return s.String() } // for %#v
func (s secret) LogValue() slog.Value         { return slog.StringValue(s.String()) }
func (s secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil } // for JSON

// readSecret takes the value of the variable name, or the content of the file
// that name_FILE points to.
func readSecret(env map[string]string, name string) (s secret, source string, err error) {
	value, path := env[name], env[name+"_FILE"]
	switch {
	case value != "" && path != "":
		return secret{}, "", fmt.Errorf("set %s or %s_FILE, not both", name, name)
	case value != "":
		return newSecret(value), "environment", nil
	case path == "":
		return secret{}, "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return secret{}, "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	value = strings.TrimRight(string(data), "\r\n") // editors like to add one
	if value == "" {
		return secret{}, "", errors.New(name + "_FILE: " + path + " is empty")
	}
	return newSecret(value), "file " + path, nil
}
```

`reveal` is deliberately a conspicuous name. In a code review, you search for it, and see every place where a secret is used. In our shop, there are two outside this file, both in `main.go`.

### **Step 2 — The configuration**

**`cmd/shopapi/config.go`**

```go
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"example.com/shop/internal/httpapi"
)

const usage = `Usage: shopapi [flags] [command]

Commands:
  (none)   run the API
  migrate  change the tables, then stop
  config   show the settings and where they come from, then stop

Every flag can also be set in the environment: -log-level is SHOP_LOG_LEVEL.
A flag wins over the environment. Secrets have no flags, because everybody on
this computer could see them:
  DATABASE_URL, ADMIN_EMAIL, ADMIN_PASSWORD
DATABASE_URL_FILE and ADMIN_PASSWORD_FILE read them from a file.

Flags:
`

type config struct {
	command       string // "", "migrate" or "config"
	http          httpapi.Config
	databaseURL   secret
	dbConns       int
	adminEmail    string // optional
	adminPassword secret
	logFormat     string     // text or json
	logLevel      slog.Level // the least important level that we want to see

	settings []setting // the same once more, for people
	warnings []string
}

// setting is one line of "shopapi config".
type setting struct{ name, value, source string }

// loadConfig is the only place that knows where settings come from.
// environ has the form of os.Environ().
func loadConfig(args, environ []string) (config, error) {
	env := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}

	var cfg config
	flags := flag.NewFlagSet("shopapi", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), usage)
		flags.PrintDefaults()
	}
	flags.StringVar(&cfg.http.Addr, "addr", "localhost:8080", "address to listen on")
	flags.StringVar(&cfg.http.Origin, "origin", "http://localhost:5173", "web page allowed to call this API")
	flags.DurationVar(&cfg.http.RequestTimeout, "request-timeout", 10*time.Second, "time limit per request")
	flags.DurationVar(&cfg.http.DrainDelay, "drain-delay", 0, "wait before closing the port")
	flags.DurationVar(&cfg.http.Grace, "grace", 20*time.Second, "time to finish running work")
	flags.IntVar(&cfg.dbConns, "db-conns", 10, "size of the connection pool")
	flags.StringVar(&cfg.logFormat, "log-format", "text", "text (for people) or json (for machines)")
	flags.TextVar(&cfg.logLevel, "log-level", slog.LevelInfo, "debug, info, warn or error")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	cfg.command = flags.Arg(0)

	errs := cfg.fromEnv(flags, env) // all problems at once, not one per start
	errs = append(errs, cfg.readSecrets(env)...)
	errs = append(errs, cfg.validate())
	return cfg, errors.Join(errs...)
}

// envName turns the flag "log-level" into SHOP_LOG_LEVEL.
func envName(flagName string) string {
	return "SHOP_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// fromEnv fills in what wasn't given as a flag.
func (c *config) fromEnv(flags *flag.FlagSet, env map[string]string) (errs []error) {
	source := map[string]string{}
	flags.Visit(func(f *flag.Flag) { source[f.Name] = "flag" }) // only those that were given
	known := map[string]bool{}
	flags.VisitAll(func(f *flag.Flag) {
		name := envName(f.Name)
		known[name] = true
		if value := env[name]; value != "" && source[f.Name] == "" {
			if err := flags.Set(f.Name, value); err != nil {
				errs = append(errs, fmt.Errorf("%s=%q: %w", name, value, err))
				_ = flags.Set(f.Name, f.DefValue) // one complaint is enough
			}
			source[f.Name] = "environment"
		}
		if source[f.Name] == "" {
			source[f.Name] = "default"
		}
		c.settings = append(c.settings, setting{name, f.Value.String(), source[f.Name]})
	})
	for name := range env { // probably a typo
		if strings.HasPrefix(name, "SHOP_") && !known[name] {
			c.warnings = append(c.warnings, "unknown variable "+name)
		}
	}
	slices.Sort(c.warnings)
	return errs
}

func (c *config) readSecrets(env map[string]string) []error {
	var err1, err2 error
	var source1, source2 string
	c.databaseURL, source1, err1 = readSecret(env, "DATABASE_URL")
	c.adminPassword, source2, err2 = readSecret(env, "ADMIN_PASSWORD")
	c.adminEmail = env["ADMIN_EMAIL"]
	c.settings = append(c.settings,
		setting{"DATABASE_URL", c.databaseURL.String(), source1},
		setting{"ADMIN_PASSWORD", c.adminPassword.String(), source2})
	if err1 == nil && !c.databaseURL.isSet() {
		err1 = errors.New("DATABASE_URL is not set")
	}
	if err2 == nil && c.adminPassword.isSet() != (c.adminEmail != "") {
		err2 = errors.New("ADMIN_EMAIL and ADMIN_PASSWORD belong together: set both or none")
	}
	return []error{err1, err2}
}

// validate finds values that have the right type, but make no sense.
func (c *config) validate() error {
	var errs []error
	check := func(ok bool, flagName, message string) {
		if !ok {
			errs = append(errs, fmt.Errorf("-%s (or %s) %s", flagName, envName(flagName), message))
		}
	}
	_, _, err := net.SplitHostPort(c.http.Addr)
	check(err == nil, "addr", "must look like localhost:8080 or :8080")
	origin, err := url.Parse(c.http.Origin)
	check(err == nil && origin.Host != "" && c.http.Origin == origin.Scheme+"://"+origin.Host,
		"origin", "must look like https://shop.example, without a slash at the end")
	check(c.http.RequestTimeout > 0, "request-timeout", "must be above 0")
	check(c.http.DrainDelay >= 0, "drain-delay", "must not be negative")
	check(c.http.Grace > 0, "grace", "must be above 0")
	check(c.dbConns >= 2, "db-conns", "must be at least 2") // migrating needs two
	check(c.logFormat == "text" || c.logFormat == "json", "log-format", "must be text or json")
	if !slices.Contains([]string{"", "migrate", "config"}, c.command) {
		errs = append(errs, fmt.Errorf("unknown command: %s", c.command))
	}
	return errors.Join(errs...)
}

// print writes the table for "shopapi config".
func (c *config) print(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, s := range c.settings {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", s.name, s.value, s.source)
	}
	return tw.Flush()
}

// LogValue lists the settings that differ from the default.
func (c config) LogValue() slog.Value {
	var attrs []slog.Attr
	for _, s := range c.settings {
		if s.source != "" && s.source != "default" {
			attrs = append(attrs, slog.String(s.name, s.value))
		}
	}
	return slog.GroupValue(attrs...)
}
```

- **We don't write the variables down one by one.** The `flag` package knows all flags, so `envName` can calculate the names. A new flag automatically has a variable, a line in `shopapi config`, and a line in the help
- **`flags.Visit`** only visits the flags that were really given. **`VisitAll`** visits all of them
- **An empty variable is like a missing one.** `SHOP_GRACE=` usually means: "I don't want to set this"
- **`flags.Set(f.Name, f.DefValue)`** after an error isn't pedantry. Without it, a typo in `SHOP_GRACE` gave me two messages: "parse error", and "must be above 0". The second one is confusing
- **An unknown `SHOP_...` is only a warning.** Kubernetes, for example, adds variables of its own, such as `SHOP_PORT`, if a service is called "shop". An error would stop your program because of somebody else's variable
- **The slash after the origin** is a real trap. Browsers send `https://shop.example`, without a slash. With one, no request would ever match, and CORS would block everything

### **Step 3 — `main.go`**

```go
	cfg, err := loadConfig(os.Args[1:], os.Environ())
	if errors.Is(err, flag.ErrHelp) {
		return // the flag package has already printed the help
	}
	if cfg.command == "config" { // also shows a broken configuration
		err = errors.Join(err, cfg.print(os.Stdout))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad configuration:\n%v\n", err) // there's no logger yet
		os.Exit(2)
	}
	if cfg.command == "config" {
		return
	}
	logger := logging.New(os.Stderr, cfg.logFormat, cfg.logLevel)
	slog.SetDefault(logger) // for other people's packages. Ours get it as a parameter
```

And at the beginning of `run`:

```go
	logger.InfoContext(ctx, "starting", "config", cfg)
	for _, warning := range cfg.warnings {
		logger.WarnContext(ctx, "configuration", "problem", warning)
	}
	pool, err := postgres.Open(ctx, cfg.databaseURL.reveal(), cfg.dbConns)
```

`cfg.migrate` becomes `cfg.command == "migrate"`, and `Register` gets `cfg.adminPassword.reveal()`.

Yes, we really log the whole configuration. `LogValue` takes care that only the settings appear that somebody has changed. After a bad night, "what was different on this server?" is the first question.

### **Step 4 — Tests**

**`cmd/shopapi/secret_test.go`**

```go
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whatever somebody does with a config, the password doesn't come out.
func TestSecretStaysSecret(t *testing.T) {
	cfg := config{adminPassword: newSecret("s3cret")}
	out := &bytes.Buffer{}
	for _, v := range []any{cfg.adminPassword, &cfg.adminPassword, cfg, &cfg, []secret{cfg.adminPassword}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			fmt.Fprintf(out, format+"\n", v)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(data)
		slog.New(slog.NewJSONHandler(out, nil)).Info("x", "v", v)
		slog.New(slog.NewTextHandler(out, nil)).Info("x", "v", v)
	}
	for _, leak := range []string{"s3cret", fmt.Sprintf("%x", "s3cret")} {
		if strings.Contains(out.String(), leak) {
			t.Errorf("%q is in the output:\n%s", leak, out)
		}
	}
	if got := cfg.adminPassword.reveal(); got != "s3cret" {
		t.Errorf("reveal() = %q", got)
	}
}

func TestReadSecret(t *testing.T) {
	file := func(content string) string {
		path := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tests := []struct {
		name string
		env  map[string]string
		want string
		err  string
	}{
		{"nothing", nil, "", ""},
		{"variable", map[string]string{"PW": "abc"}, "abc", ""},
		{"file", map[string]string{"PW_FILE": file("a b c\n")}, "a b c", ""},
		{"spaces belong to the password", map[string]string{"PW_FILE": file(" abc \r\n")}, " abc ", ""},
		{"both", map[string]string{"PW": "abc", "PW_FILE": file("abc")}, "", "not both"},
		{"empty file", map[string]string{"PW_FILE": file("\n")}, "", "is empty"},
		{"no such file", map[string]string{"PW_FILE": "/no/such/file"}, "", "no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := readSecret(tt.env, "PW")
			if got.reveal() != tt.want {
				t.Errorf("got %q, want %q", got.reveal(), tt.want)
			}
			if (err != nil) != (tt.err != "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("error = %v, want %q", err, tt.err)
			}
		})
	}
}
```

**`cmd/shopapi/config_test.go`**

```go
package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

const testDB = "DATABASE_URL=postgres://shop:s3cret@db/shop"

func TestFlagEnvironmentDefault(t *testing.T) {
	cfg, err := loadConfig([]string{"-grace", "5s", "migrate"}, []string{
		testDB, "SHOP_GRACE=7s", "SHOP_LOG_LEVEL=debug", "SHOP_LOG_FORMAT=", // empty is like missing
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.http.Grace != 5*time.Second {
		t.Errorf("grace = %v, want the 5s of the flag", cfg.http.Grace)
	}
	if cfg.logLevel != slog.LevelDebug {
		t.Errorf("log level = %v, want DEBUG from the environment", cfg.logLevel)
	}
	if cfg.logFormat != "text" || cfg.http.Addr != "localhost:8080" {
		t.Errorf("format %q, address %q, want the defaults", cfg.logFormat, cfg.http.Addr)
	}
	if cfg.command != "migrate" || cfg.databaseURL.reveal() != "postgres://shop:s3cret@db/shop" {
		t.Errorf("command %q, database %q", cfg.command, cfg.databaseURL.reveal())
	}
}

func TestBadConfig(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  []string
		want string
	}{
		{"no database", nil, nil, "DATABASE_URL is not set"},
		{"not a duration", nil, []string{testDB, "SHOP_GRACE=5 minutes"}, `SHOP_GRACE="5 minutes"`},
		{"no time at all", []string{"-request-timeout", "0"}, []string{testDB}, "-request-timeout"},
		{"no port", nil, []string{testDB, "SHOP_ADDR=localhost"}, "SHOP_ADDR"},
		{"slash after the origin", nil, []string{testDB, "SHOP_ORIGIN=https://shop.example/"}, "without a slash"},
		{"too few connections", []string{"-db-conns", "1"}, []string{testDB}, "-db-conns"},
		{"unknown format", []string{"-log-format", "xml"}, []string{testDB}, "-log-format"},
		{"half an administrator", nil, []string{testDB, "ADMIN_EMAIL=a@example.com"}, "belong together"},
		{"unknown command", []string{"migrat"}, []string{testDB}, "migrat"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(tt.args, tt.env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}

	_, err := loadConfig([]string{"-db-conns", "1"}, []string{"SHOP_GRACE=soon"})
	if n := strings.Count(err.Error(), "\n") + 1; n != 3 {
		t.Errorf("%d problems, want all 3 at once: %v", n, err)
	}
}

func TestPrintConfig(t *testing.T) {
	cfg, err := loadConfig([]string{"-grace", "5s"}, []string{testDB, "SHOP_ADRR=:80"})
	if err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	if err := cfg.print(out); err != nil {
		t.Fatal(err)
	}
	table := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"SHOP_GRACE 5s flag", "SHOP_DB_CONNS 10 default", "DATABASE_URL [set] environment"} {
		if !strings.Contains(table, want) {
			t.Errorf("%q is missing in:\n%s", want, out)
		}
	}
	if len(cfg.warnings) != 1 || !strings.Contains(cfg.warnings[0], "SHOP_ADRR") {
		t.Errorf("warnings = %q, want one about the typo", cfg.warnings)
	}
}
```

In **`run_test.go`**, `testConfig` passes a list such as `"DATABASE_URL=" + pgtest.URL(t)`. And `start` now also reads the log of the whole program, and looks for secrets in it:

```go
// start runs the whole program. stop is what Ctrl+C does. It also checks that
// no secret was logged.
func start(t *testing.T, cfg config) (url string, stop func() error) {
	t.Helper()
	logs, w := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		result <- run(ctx, cfg, slog.New(slog.NewJSONHandler(w, nil)))
		_ = w.Close()
	}()
	urls, read := make(chan string, 1), make(chan struct{})
	all := &bytes.Buffer{} // the log once more, as text
	go func() {            // reads until the end, or the program would block when logging
		defer close(read)
		for dec := json.NewDecoder(io.TeeReader(logs, all)); ; {
			var line struct{ Msg, URL string }
			if dec.Decode(&line) != nil {
				return
			}
			if line.Msg == "listening" {
				urls <- line.URL
			}
		}
	}()
	stop = func() error {
		cancel()
		err := <-result
		<-read
		for _, s := range []secret{cfg.databaseURL, cfg.adminPassword} {
			if strings.Contains(all.String(), s.reveal()) {
				t.Errorf("%q is in the log", s.reveal())
			}
		}
		return err
	}
	select {
	case url = <-urls:
		return url, stop
	case err := <-result:
		t.Fatalf("the program stopped: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the program doesn't start")
	}
	return "", nil
}
```

### **Step 5 — For your laptop**

**`.env.example`**

```bash
# Settings for your own computer. "make run" copies this file to .env, and
# .env is never committed. All settings: go run ./cmd/shopapi -h

# The test database is enough to try things. It forgets everything when it stops.
DATABASE_URL='postgres://learn:learn@localhost:5435/learn'

ADMIN_EMAIL='admin@example.com'
ADMIN_PASSWORD='only for my laptop'

SHOP_LOG_LEVEL=debug
```

**`.gitignore`**

```
bin/
.env
```

In the **`Makefile`**:

```make
.PHONY: run
run: db ## Run the shop with the settings in .env
	@test -f .env || cp .env.example .env
	set -a; . ./.env; set +a; go run ./cmd/shopapi migrate && go run ./cmd/shopapi
```

- **`.env.example` is committed, and `.env` isn't.** A new colleague types `make run`, and the shop is running
- **`set -a`** tells the shell to pass on every variable from now on. `. ./.env` reads the file. That's all that packages like `dotenv` do
- **Never use `.env` on a server.** There, the settings come from systemd, Podman or Kubernetes

### **Try it**

```
$ SHOP_GRACE='5 minutes' SHOP_ORIGIN=https://shop.example/ bin/shopapi -db-conns 1
bad configuration:
SHOP_GRACE="5 minutes": parse error
DATABASE_URL is not set
-origin (or SHOP_ORIGIN) must look like https://shop.example, without a slash at the end
-db-conns (or SHOP_DB_CONNS) must be at least 2
```

Four mistakes, one attempt. (It would have to be `5m`.)

```
$ export DATABASE_URL_FILE=/run/secrets/database_url
$ SHOP_LOG_LEVEL=debug bin/shopapi -grace 5s config
SHOP_ADDR             localhost:8080         default
SHOP_DB_CONNS         10                     default
SHOP_DRAIN_DELAY      0s                     default
SHOP_GRACE            5s                     flag
SHOP_LOG_FORMAT       text                   default
SHOP_LOG_LEVEL        DEBUG                  environment
SHOP_ORIGIN           http://localhost:5173  default
SHOP_REQUEST_TIMEOUT  10s                    default
DATABASE_URL          [set]                  file /run/secrets/database_url
ADMIN_PASSWORD        [not set]
```

```
$ SHOP_ADRR=x make run
level=INFO msg=starting config.SHOP_LOG_LEVEL=DEBUG config.DATABASE_URL=[set] config.ADMIN_PASSWORD=[set]
level=WARN msg=configuration problem="unknown variable SHOP_ADRR"
...
level=INFO msg=listening url=http://127.0.0.1:8080
```

### **What did we practice?**

- **The table answers most questions** of the kind "but I've set that!" You see at once that the flag was stronger
- **`environ` is a parameter.** So no test needs `t.Setenv`, and all of them could run in parallel
- **`TestSecretStaysSecret` tries 45 ways** to print a secret. I built in seven mistakes on purpose. The first version of the tests missed one: `"db", cfg.databaseURL.reveal()` in the start line. No type can help against that. That's why `start` now searches the real log
- **`secret` doesn't make anything safe.** The text is still in memory, and whoever calls `reveal` can do anything with it. It only helps against **accidents**. But almost all leaks are accidents

## **6. Common mistakes**

| Mistake                                             | Fix |
| --------------------------------------------------- | --- |
| `os.Getenv` in the middle of the code               | Read once, in one function |
| A default for a password: `getenv("PW", "admin")`   | None. Better not to start |
| A password as a flag                                | Environment or file |
| `.env` in Git                                       | `.gitignore`, and an example without real values |
| A leaked password is only deleted                   | Change it |
| `if env == "production"`                            | One switch per thing |
| Stopping at the first mistake                       | `errors.Join` |
| `timeout=30`: seconds? minutes?                     | `time.Duration`: `30s` |
| `type Secret string` with only `String()`           | All methods, a pointer, and a test |
| `"invalid value: " + password` in an error          | Name the variable, not the value |
| The same password on the laptop and the server      | A separate one for each |

## **7. Practice exercises**

### **Exercise 1 — See it yourself**

Start the shop with `make run`. Find its process ID with `pgrep shopapi`. What do you find in `/proc/<ID>/cmdline`, and in `/proc/<ID>/environ`? Now use `DATABASE_URL_FILE`. What has changed?

### **Exercise 2 — A new setting**

"At most 100 products per page" is fixed in `handleList`. Make it a setting. What do you have to change, and what happens by itself? And is it a setting at all?

### **Exercise 3 — Other people can read it**

`readSecret` should warn if the file can be read by everybody (`info.Mode().Perm() & 0o004`). A warning or an error? Look at the rights of the file in `/run/secrets` before you decide.

### **Exercise 4 — An unencrypted database**

With `sslmode=disable`, the password and all orders travel through the network in plain text. That's fine on `localhost`. Refuse it for all other hosts. `pgx.ParseConfig` tells you the host and whether TLS is used. But what about the default, `prefer`?

### **Exercise 5 — A new password without a restart**

The password of the database should change every month. With `DATABASE_URL_FILE`, the new one could be read from the file for every new connection (`stdlib.OptionBeforeConnect`). Which connections still use the old password, and for how long? Look at the settings of the pool.

### **Exercise 6 — Find the problems**

```go
var Config = struct {
	Port    string
	JWTKey  string
	Timeout int
}{
	Port:    os.Getenv("PORT"),
	JWTKey:  getenv("JWT_KEY", "secret123"),
	Timeout: atoi(os.Getenv("TIMEOUT")),
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func main() {
	log.Printf("starting with %+v", Config)
	if os.Getenv("ENV") != "production" {
		http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	...
}
```

There are at least seven. Which one lets a stranger log in as an administrator, and nobody notices?

### **Bonus — A secret that travels**

`postgres.Open` still takes a `string`. Move `secret` into a package `internal/secret`, so that the text is only revealed at the last moment. What gets better? What becomes harder in the tests? Is it worth it for our shop?

## **Phase 8 progress**

**Production Go**

# **2/7**

- 55\. Structured Logging ✅
- 56\. Configuration & Secrets ✅
- 57\. Observability
- 58\. Profiling
- 59\. Containerizing
- 60\. CI/CD
- 61\. Resilience & Security + Phase 8 capstone

Next lesson — **Lesson 57: Observability**: the log tells you what happened to **one** request. But is the shop slower than yesterday? How many orders fail per minute? And where does a slow request spend its time? For that, you'll add metrics with Prometheus and traces with OpenTelemetry.
