//go:build parity

// Package parity checks that package sqlite's options do what
// mattn/go-sqlite3's do. Both drivers have the same name, so rename one:
//
//	go test -tags parity -ldflags="-X github.com/sprisa/zigo/sqlite.driverName=zigo" ./parity
package parity

import (
	"database/sql"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	_ "github.com/sprisa/zigo/sqlite"
)

var booleans = []string{"0", "1", "no", "YES", "false", "True", "off", "ON", "", "2", "maybe"}

// options are mattn/go-sqlite3's, with values that are good, bad and empty.
var options = map[string][]string{
	"_auto_vacuum":              {"0", "1", "2", "none", "FULL", "Incremental", "", "3", "on"},
	"_busy_timeout":             {"0", "1234", "-1", "", "5s", "1.5"},
	"_cache_size":               {"0", "100", "-2000", "", "1.5", "big"},
	"_case_sensitive_like":      booleans,
	"_defer_foreign_keys":       booleans,
	"_foreign_keys":             booleans,
	"_ignore_check_constraints": booleans,
	"_journal_mode":             {"delete", "TRUNCATE", "Persist", "memory", "wal", "WAL", "off", "", "0", "wal2"},
	"_loc":                      {"auto", "AUTO", "UTC", "America/New_York", "", "Nowhere/Land"},
	"_locking_mode":             {"normal", "EXCLUSIVE", "", "shared"},
	"_mutex":                    {"no", "FULL", "", "yes"},
	"_query_only":               booleans,
	"_recursive_triggers":       booleans,
	"_secure_delete":            append([]string{"fast", "FAST"}, booleans...),
	"_stmt_cache_size":          {"0", "1", "100", "", "-1", "x"},
	"_synchronous":              {"0", "off", "1", "NORMAL", "2", "Full", "3", "extra", "", "4"},
	"_txlock":                   {"immediate", "EXCLUSIVE", "Deferred", "", "shared"},
	"_writable_schema":          booleans,
}

var aliases = map[string]string{
	"_vacuum": "_auto_vacuum", "_timeout": "_busy_timeout", "_cslike": "_case_sensitive_like",
	"_defer_fk": "_defer_foreign_keys", "_fk": "_foreign_keys", "_journal": "_journal_mode",
	"_locking": "_locking_mode", "_rt": "_recursive_triggers", "_sync": "_synchronous",
}

var pragmas = []string{"auto_vacuum", "busy_timeout", "cache_size", "defer_foreign_keys", "foreign_keys",
	"ignore_check_constraints", "journal_mode", "locking_mode", "query_only", "recursive_triggers",
	"secure_delete", "synchronous", "writable_schema"}

var setsSynchronous = regexp.MustCompile(`_sync(hronous)?=.`)

// state opens a new database with a driver, and describes its settings, or
// that opening it failed.
func state(t *testing.T, driver, format string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.db")
	db, err := sql.Open(driver, fmt.Sprintf(format, path))
	if err != nil {
		return "error"
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		return "error"
	}
	var b strings.Builder
	query := func(name, q string) {
		var v any
		if err := db.QueryRow(q).Scan(&v); err != nil {
			v = "error"
		}
		fmt.Fprintf(&b, "%s=%v ", name, v)
	}
	query("like", "SELECT 'a' LIKE 'A'")
	for _, p := range pragmas {
		if p == "synchronous" && !setsSynchronous.MatchString(format) {
			// Without a value, mattn/go-sqlite3 always sets NORMAL. This
			// driver leaves SQLite's default, which is safer.
			continue
		}
		query(p, "PRAGMA "+p)
	}
	// Which location times are in, and what a transaction locks.
	if !strings.Contains(format, "_query_only") {
		if _, err := db.Exec("CREATE TABLE t(at DATETIME); INSERT INTO t VALUES('2024-07-01 12:00:00')"); err != nil {
			fmt.Fprint(&b, "create failed ")
		}
		var at time.Time
		if err := db.QueryRow("SELECT at FROM t").Scan(&at); err != nil {
			fmt.Fprintf(&b, "no time ")
		}
		fmt.Fprintf(&b, "time=%s ", at.Format(time.RFC3339+" MST"))
		tx, err := db.Begin()
		if err != nil {
			return b.String() + "begin failed"
		}
		defer tx.Rollback()
		other, err := sql.Open(driver, path+"?_timeout=0")
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		_, readErr := other.Exec("SELECT count(*) FROM sqlite_schema")
		_, writeErr := other.Exec("BEGIN IMMEDIATE; ROLLBACK")
		fmt.Fprintf(&b, "others can read=%v write=%v ", readErr == nil, writeErr == nil)
	}
	return b.String()
}

func compare(t *testing.T, format string) {
	t.Helper()
	want, got := state(t, "sqlite3", format), state(t, "zigo", format)
	if got != want {
		t.Errorf("%s\n zigo: %s\nmattn: %s", format, got, want)
	}
}

// The comparison can tell the kinds of transaction apart.
func TestTransactionLocks(t *testing.T) {
	for option, want := range map[string]string{
		"deferred": "read=true write=true", "immediate": "read=true write=false", "exclusive": "read=false write=false",
	} {
		for _, driver := range []string{"sqlite3", "zigo"} {
			if got := state(t, driver, "%s?_txlock="+option); !strings.Contains(got, want) {
				t.Errorf("%s with _txlock=%s: %s, want %s", driver, option, got, want)
			}
		}
	}
}

func TestOptions(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(options)) {
		names := []string{name}
		for alias, main := range aliases {
			if main == name {
				names = append(names, alias)
			}
		}
		for _, n := range names {
			for _, value := range options[name] {
				for _, prefix := range []string{"%s?", "file:%s?mode=rwc&"} {
					compare(t, prefix+n+"="+value)
				}
			}
		}
	}
}

func TestOptionsTogether(t *testing.T) {
	for _, o := range []string{
		"", "vfs=unix-none", "vfs=missing", "mode=ro", "cache=shared&mode=memory",
		"_foreign_keys=1&_fk=0", "_foreign_keys=0&_fk=1", "_fk=1&_fk=0",
		"_journal=wal&_vacuum=full&_fk=1&_sync=off&_timeout=99&_cslike=1&_rt=1&_cache_size=-99&_secure_delete=fast",
		"_query_only=1&_fk=1", "_locking=exclusive&_journal=wal&_sync=full",
		"_txlock=immediate&_loc=auto&_mutex=full&_stmt_cache_size=5",
	} {
		compare(t, "%s?"+o)
		compare(t, "file:%s?"+o)
	}
}

// The test covers every option in mattn/go-sqlite3's source, so this fails
// if a new version adds one. User authentication is the only one that is
// not supported: that driver ignores it, and package sqlite returns an
// error, since SQLite no longer has it.
func TestCoversEveryOption(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/mattn/go-sqlite3").Output()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "sqlite3.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:params\.Get\(|params\[|pkey = )"(_[a-z_]+)"`).FindAllStringSubmatch(string(source), -1) {
		found[m[1]] = true
	}
	if len(found) < 25 {
		t.Fatalf("found only %d options in mattn/go-sqlite3's source: %v", len(found), slices.Sorted(maps.Keys(found)))
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if strings.HasPrefix(name, "_auth") {
			if got := state(t, "zigo", "%s?"+name+"=x"); got != "error" {
				t.Errorf("%s is not an error: %s", name, got)
			}
		} else if options[name] == nil && aliases[name] == "" {
			t.Errorf("mattn/go-sqlite3's option %s is not tested", name)
		}
	}
	t.Logf("%d options: %v", len(found), slices.Sorted(maps.Keys(found)))
}
