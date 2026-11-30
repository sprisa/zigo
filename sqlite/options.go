package sqlite

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// openOptions are the options in a database's name.
type openOptions struct {
	path string // What SQLite opens, which can be a URI with its own options.
	vfs  string // Empty for SQLite's default.
	// pragmas are run in order on the new connection, without "PRAGMA ".
	pragmas     []string
	busyTimeout int32 // Milliseconds.
	fullMutex   bool
	maxIdle     int
	// For database/sql.
	begin string
	loc   *time.Location // For times read from columns, or nil for their own.
}

// choices are an option's values, in lower case, and what each becomes.
type choices map[string]string

var booleans = choices{
	"0": "0", "no": "0", "false": "0", "off": "0",
	"1": "1", "yes": "1", "true": "1", "on": "1",
}

// pragmaOption is an option that sets a pragma of almost the same name.
type pragmaOption struct {
	name, alias string
	pragma      string
	choices     choices // Or nil for a number.
}

// pragmaOptions are in the order mattn/go-sqlite3 runs them, which matters:
// auto_vacuum, for example, must come before anything that writes to a new
// database. queryOnly comes after all of them.
var pragmaOptions = []pragmaOption{
	{"_auto_vacuum", "_vacuum", "auto_vacuum", choices{
		"0": "0", "none": "0", "1": "1", "full": "1", "2": "2", "incremental": "2",
	}},
	{"_case_sensitive_like", "_cslike", "case_sensitive_like", booleans},
	{"_defer_foreign_keys", "_defer_fk", "defer_foreign_keys", booleans},
	{"_foreign_keys", "_fk", "foreign_keys", booleans},
	{"_ignore_check_constraints", "", "ignore_check_constraints", booleans},
	{"_journal_mode", "_journal", "journal_mode", choices{
		"delete": "DELETE", "truncate": "TRUNCATE", "persist": "PERSIST",
		"memory": "MEMORY", "wal": "WAL", "off": "OFF",
	}},
	{"_locking_mode", "_locking", "locking_mode", choices{"normal": "NORMAL", "exclusive": "EXCLUSIVE"}},
	{"_recursive_triggers", "_rt", "recursive_triggers", booleans},
	{"_secure_delete", "", "secure_delete", func() choices {
		c := maps.Clone(booleans)
		c["fast"] = "FAST"
		return c
	}()},
	{"_synchronous", "_sync", "synchronous", choices{
		"0": "OFF", "off": "OFF", "1": "NORMAL", "normal": "NORMAL",
		"2": "FULL", "full": "FULL", "3": "EXTRA", "extra": "EXTRA",
	}},
	{"_writable_schema", "", "writable_schema", booleans},
	{"_cache_size", "", "cache_size", nil},
}

// queryOnly runs last, since it would stop pragmas that write.
var queryOnly = pragmaOption{"_query_only", "", "query_only", booleans}

// otherOptions are the options that are not for a single pragma.
var otherOptions = []string{"_busy_timeout", "_timeout", "_loc", "_mutex", "_pragma", "_stmt_cache_size", "_txlock"}

// parseName parses a database's name. See the package documentation.
func parseName(name string) (openOptions, error) {
	o := openOptions{path: name, busyTimeout: defaultBusyTimeout, maxIdle: defaultMaxIdle, begin: "BEGIN"}
	if strings.IndexByte(name, 0) >= 0 {
		return o, errors.New("sqlite: the database's name has a zero byte")
	}
	path, query, ok := strings.Cut(name, "?")
	if !ok || path == "" {
		return o, nil
	}
	if strings.HasPrefix(name, "file:") {
		// SQLite reads its own options, and ignores ours.
		query, _, _ = strings.Cut(query, "#")
	} else {
		o.path = path
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return o, fmt.Errorf("sqlite: the database's name: %w", err)
	}
	if err := checkOptions(values); err != nil {
		return o, err
	}
	o.vfs = values.Get("vfs")

	for _, p := range pragmaOptions {
		if o.pragmas, err = p.add(o.pragmas, values); err != nil {
			return o, err
		}
	}
	for _, p := range values["_pragma"] {
		// Only name(value) or name=value, so that it cannot run other SQL.
		if strings.Contains(p, ";") {
			return o, fmt.Errorf("sqlite: bad _pragma %q", p)
		}
		o.pragmas = append(o.pragmas, p)
	}
	if o.pragmas, err = queryOnly.add(o.pragmas, values); err != nil {
		return o, err
	}

	if name, value := getOption(values, "_busy_timeout", "_timeout"); value != "" {
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil {
			return o, fmt.Errorf("sqlite: bad %s %q; want milliseconds", name, value)
		}
		o.busyTimeout = int32(n)
	}
	if value := values.Get("_stmt_cache_size"); value != "" {
		n, err := strconv.ParseUint(value, 10, 31)
		if err != nil {
			return o, fmt.Errorf("sqlite: bad _stmt_cache_size %q; want a number, 0 or more", value)
		}
		o.maxIdle = int(n)
	}
	if value := values.Get("_mutex"); value != "" {
		mutex, err := choices{"no": "", "full": "full"}.get("_mutex", value)
		if err != nil {
			return o, err
		}
		o.fullMutex = mutex != ""
	}
	if value := values.Get("_txlock"); value != "" {
		if o.begin, err = (choices{
			"deferred": "BEGIN", "immediate": "BEGIN IMMEDIATE", "exclusive": "BEGIN EXCLUSIVE",
		}).get("_txlock", value); err != nil {
			return o, err
		}
	}
	if value := values.Get("_loc"); strings.EqualFold(value, "auto") {
		o.loc = time.Local
	} else if value != "" {
		if o.loc, err = time.LoadLocation(value); err != nil {
			return o, fmt.Errorf("sqlite: bad _loc %q: %w", value, err)
		}
	}
	return o, nil
}

// checkOptions returns an error for options that start with "_", as
// drivers' own do, but that this driver does not have. Ignoring one could,
// for example, leave foreign keys off without anyone noticing.
func checkOptions(values url.Values) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !strings.HasPrefix(name, "_") || slices.Contains(otherOptions, name) || name == queryOnly.name ||
			slices.ContainsFunc(pragmaOptions, func(p pragmaOption) bool { return name == p.name || name == p.alias }) {
			continue
		}
		if name == "_auth" || strings.HasPrefix(name, "_auth_") {
			return fmt.Errorf("sqlite: the option %s is not supported, because SQLite no longer has user authentication: "+
				"anyone who can read the database's file can open it", name)
		}
		return fmt.Errorf("sqlite: unknown option %s", name)
	}
	return nil
}

// getOption returns an option's value, or "", and which of its names it is
// for. As in mattn/go-sqlite3, the alias has priority.
func getOption(values url.Values, name, alias string) (usedName, value string) {
	if alias != "" && values.Get(alias) != "" {
		return alias, values.Get(alias)
	}
	return name, values.Get(name)
}

// add adds the option's pragma to pragmas, if values has the option.
func (p pragmaOption) add(pragmas []string, values url.Values) ([]string, error) {
	name, value := getOption(values, p.name, p.alias)
	if value == "" {
		return pragmas, nil
	}
	if p.choices == nil {
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil || n == math.MinInt32 {
			return nil, fmt.Errorf("sqlite: bad %s %q; want a number", name, value)
		}
		return append(pragmas, fmt.Sprintf("%s = %d", p.pragma, n)), nil
	}
	setting, err := p.choices.get(name, value)
	if err != nil {
		return nil, err
	}
	return append(pragmas, p.pragma+" = "+setting), nil
}

// get returns what an option's value becomes.
func (c choices) get(name, value string) (string, error) {
	setting, ok := c[strings.ToLower(value)]
	if !ok {
		return "", fmt.Errorf("sqlite: bad %s %q; want one of: %s", name, value,
			strings.Join(slices.Sorted(maps.Keys(c)), ", "))
	}
	return setting, nil
}
