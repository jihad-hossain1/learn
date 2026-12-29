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
