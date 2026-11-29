package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseName(t *testing.T) {
	defaults := func(path string, change func(*openOptions)) openOptions {
		o := openOptions{path: path, busyTimeout: defaultBusyTimeout, maxIdle: defaultMaxIdle, begin: "BEGIN"}
		if change != nil {
			change(&o)
		}
		return o
	}
	for _, c := range []struct {
		name string
		want openOptions
	}{
		{"a.db", defaults("a.db", nil)},
		{":memory:", defaults(":memory:", nil)},
		{":memory:?_fk=1", defaults(":memory:", func(o *openOptions) { o.pragmas = []string{"foreign_keys = 1"} })},
		// As in mattn/go-sqlite3, the name cannot be empty.
		{"?_fk=1", defaults("?_fk=1", nil)},
		// SQLite's own options only work in URIs, apart from vfs.
		{"a.db?mode=ro&cache=shared&vfs=unix-none", defaults("a.db", func(o *openOptions) { o.vfs = "unix-none" })},
		{"file:a.db?mode=ro&_txlock=immediate#_fk=1", defaults("file:a.db?mode=ro&_txlock=immediate#_fk=1",
			func(o *openOptions) { o.begin = "BEGIN IMMEDIATE" })},
		// The order is fixed. _pragma can change the other options, and
		// query_only comes after everything that may write.
		{"a.db?_query_only=1&_pragma=user_version(7)&_journal=wal&_pragma=foreign_keys%3D0&_fk=on&_vacuum=Full",
			defaults("a.db", func(o *openOptions) {
				o.pragmas = []string{"auto_vacuum = 1", "foreign_keys = 1", "journal_mode = WAL",
					"user_version(7)", "foreign_keys=0", "query_only = 1"}
			})},
		// Short names have priority, and empty values have no effect.
		{"a.db?_foreign_keys=1&_fk=0&_sync=&_synchronous=extra&_loc=&_mutex=&_timeout=", defaults("a.db", func(o *openOptions) {
			o.pragmas = []string{"foreign_keys = 0", "synchronous = EXTRA"}
		})},
		{"a.db?_mutex=FULL&_busy_timeout=9&_stmt_cache_size=0&_loc=UTC&_txlock=Exclusive", defaults("a.db", func(o *openOptions) {
			o.fullMutex, o.busyTimeout, o.maxIdle, o.loc, o.begin = true, 9, 0, time.UTC, "BEGIN EXCLUSIVE"
		})},
		{"a.db?_loc=auto&_mutex=no&_timeout=-1&_txlock=deferred", defaults("a.db", func(o *openOptions) {
			o.loc, o.busyTimeout = time.Local, -1
		})},
	} {
		if got, err := parseName(c.name); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseName(%q)\ngave %+v, %v\nwant %+v", c.name, got, err, c.want)
		}
	}
	for name, want := range map[string]string{
		"a\x00b":                           "zero byte",
		"a?%zz":                            "invalid URL escape",
		"a?_pragma=x(1)%3Bdrop":            "bad _pragma",
		"a?_txlock=maybe":                  "want one of: deferred, exclusive, immediate",
		"a?_loc=Nowhere/Land":              "bad _loc",
		"a?_mutex=yes":                     "bad _mutex",
		"a?_timeout=5s":                    `bad _timeout "5s"`,
		"a?_busy_timeout=99999999999":      "bad _busy_timeout",
		"a?_stmt_cache_size=-1":            "bad _stmt_cache_size",
		"a?_cache_size=lots":               "bad _cache_size",
		"a?_fk=maybe":                      `bad _fk "maybe"`,
		"a?_journal_mode=wal2":             "want one of: delete, memory, off, persist, truncate, wal",
		"a?_journal_mode=wal%3Bdrop":       "bad _journal_mode",
		"a?_query_only=2":                  "bad _query_only",
		"a?_foreign_key=1":                 "unknown option _foreign_key",
		"a?_Foreign_Keys=1":                "unknown option _Foreign_Keys",
		"file:a?_time_format=sqlite":       "unknown option _time_format",
		"a?_auth&_auth_user=u&_auth_pass=": "no longer has user authentication",
		"file:a?_auth_pass=secret":         "no longer has user authentication",
	} {
		_, err := parseName(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseName(%q) gave %v, want an error with %q", name, err, want)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("parseName(%q) put the password in its error: %v", name, err)
		}
	}
}

// Each option that sets a pragma does, under each of its names, with each
// value. The values are read back from SQLite.
func TestPragmaOptions(t *testing.T) {
	requireSQLite(t)
	// What reading the pragma gives for each setting, if not the setting.
	readBack := map[string]string{
		"synchronous OFF": "0", "synchronous NORMAL": "1", "synchronous FULL": "2", "synchronous EXTRA": "3",
		"secure_delete FAST": "2",
	}
	for _, p := range append([]pragmaOption{queryOnly}, pragmaOptions...) {
		values := p.choices
		if values == nil {
			values = choices{"1234": "1234", "-500": "-500"}
		}
		for _, name := range []string{p.name, p.alias} {
			if name == "" {
				continue
			}
			for value, setting := range values {
				want, ok := readBack[p.pragma+" "+setting]
				if !ok {
					want = strings.ToLower(setting)
				}
				path := filepath.Join(t.TempDir(), "a.db")
				c, err := Open(path + "?" + name + "=" + strings.ToUpper(value))
				if err != nil {
					t.Errorf("%s=%s: %v", name, value, err)
					continue
				}
				if p.pragma == "case_sensitive_like" {
					// This pragma can only be set.
					if got := queryText(t, c, "SELECT 'a' NOT LIKE 'A'"); got != want {
						t.Errorf("%s=%s: LIKE's case sensitivity is %s, want %s", name, value, got, want)
					}
				} else if got := queryText(t, c, "PRAGMA "+p.pragma); got != want {
					t.Errorf("%s=%s: PRAGMA %s is %s, want %s", name, value, p.pragma, got, want)
				}
				if err := c.Close(); err != nil {
					t.Error(err)
				}
			}
		}
	}
}

func TestOptionsTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	// Regression test: options were once ignored, so this left foreign keys
	// off. The order here must not matter: auto_vacuum only works on a new
	// database, and query_only would stop the others.
	c := openTest(t, path+"?_query_only=1&_journal_mode=WAL&_foreign_keys=on&_pragma=user_version(7)&_auto_vacuum=incremental&_busy_timeout=1234")
	for pragma, want := range map[string]string{
		"query_only": "1", "journal_mode": "wal", "foreign_keys": "1", "user_version": "7", "auto_vacuum": "2", "busy_timeout": "1234",
	} {
		if got := queryText(t, c, "PRAGMA "+pragma); got != want {
			t.Errorf("%s is %s, want %s", pragma, got, want)
		}
	}
	if err := c.Exec("CREATE TABLE t(a)"); err == nil {
		t.Error("a read-only connection wrote")
	}
	c = openTest(t, path+"?_fk=1")
	mustExec(t, c, "CREATE TABLE p(id INTEGER PRIMARY KEY); CREATE TABLE c(p REFERENCES p)")
	var e *Error
	if err := c.Exec("INSERT INTO c VALUES(1)"); !errors.As(err, &e) || e.Code != 787 {
		t.Errorf("breaking a foreign key: %v", err)
	}
	for name, want := range map[string]string{"": "2", "?_journal=wal": "1"} {
		c := openTest(t, filepath.Join(t.TempDir(), "b.db")+name)
		// SQLite changes the default for WAL when it first reads the file.
		queryText(t, c, "SELECT count(*) FROM sqlite_schema")
		if got := queryText(t, c, "PRAGMA synchronous"); got != want {
			t.Errorf("with %q, synchronous is %s by default, want %s", name, got, want)
		}
	}
}

func TestMutexOption(t *testing.T) {
	// With SQLite's own locks, a connection works as usual.
	c := openTest(t, ":memory:?_mutex=full")
	mustExec(t, c, "CREATE TABLE t(a); INSERT INTO t VALUES(1), (2)")
	if got := queryText(t, c, "SELECT sum(a) FROM t"); got != "3" {
		t.Errorf("got %s", got)
	}
}

func TestStatementCacheOption(t *testing.T) {
	for _, size := range []int{0, 1, 3} {
		c := openTest(t, fmt.Sprintf(":memory:?_stmt_cache_size=%d", size))
		for i := range 5 {
			mustPrepare(t, c, fmt.Sprintf("SELECT %d", i)).Close()
		}
		if len(c.idle) != size {
			t.Errorf("%d statements kept, want %d", len(c.idle), size)
		}
	}
}

func TestVFSOption(t *testing.T) {
	requireSQLite(t)
	dir := t.TempDir()
	// The unix-dotfile VFS locks with a directory next to the file.
	for i, name := range []string{"%s?vfs=unix-dotfile", "file:%s?vfs=unix-dotfile"} {
		path := filepath.Join(dir, fmt.Sprintf("%d.db", i))
		c := openTest(t, fmt.Sprintf(name, path))
		mustExec(t, c, "CREATE TABLE t(a); BEGIN IMMEDIATE")
		if _, err := os.Stat(path + ".lock"); err != nil {
			t.Errorf("%s does not use the VFS: %v", name, err)
		}
		mustExec(t, c, "ROLLBACK")
		if c, err := Open(fmt.Sprintf(strings.Replace(name, "unix-dotfile", "missing", 1), path)); err == nil {
			t.Errorf("%s: a missing VFS succeeded", name)
			c.Close()
		}
	}
}

// SQLite's own options, in URIs.
func TestURIOptions(t *testing.T) {
	requireSQLite(t)
	path := filepath.Join(t.TempDir(), "a.db")
	if c, err := Open("file:" + path + "?mode=rw"); err == nil {
		t.Error("mode=rw created a database")
		c.Close()
	}
	c := openTest(t, "file:"+path+"?mode=rwc&cache=private&_fk=1")
	mustExec(t, c, "CREATE TABLE t(a); INSERT INTO t VALUES(1)")
	if got := queryText(t, c, "PRAGMA foreign_keys"); got != "1" {
		t.Error("the URI's _fk has no effect")
	}
	for _, options := range []string{"mode=ro", "immutable=1", "mode=ro&nolock=1"} {
		c := openTest(t, "file:"+path+"?"+options)
		if got := queryText(t, c, "SELECT a FROM t"); got != "1" {
			t.Errorf("%s: read %s", options, got)
		}
		if err := c.Exec("INSERT INTO t VALUES(2)"); err == nil {
			t.Errorf("%s: wrote", options)
		}
	}
	c = openTest(t, "file:"+path+"-none?mode=memory")
	mustExec(t, c, "CREATE TABLE t(a)")
	if _, err := os.Stat(path + "-none"); err == nil {
		t.Error("mode=memory created a file")
	}
}

// Regression test: SQLite was built without shared caches, so each
// connection to a shared database in memory silently had its own.
func TestSharedMemory(t *testing.T) {
	for _, name := range []string{"file::memory:?cache=shared", "file:shared-test?mode=memory&cache=shared"} {
		t.Run(name, func(t *testing.T) {
			db := openDB(t, name)
			ctx := context.Background()
			var conns []*sql.Conn
			for range 3 {
				c, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				conns = append(conns, c)
			}
			if _, err := conns[0].ExecContext(ctx, "CREATE TABLE t(a); INSERT INTO t VALUES('shared')"); err != nil {
				t.Fatal(err)
			}
			for i, c := range conns {
				var got string
				if err := c.QueryRowContext(ctx, "SELECT a FROM t").Scan(&got); err != nil || got != "shared" {
					t.Errorf("connection %d read %q, %v", i, got, err)
				}
			}
		})
	}
	// Separate names and plain :memory: databases stay separate.
	a, b := openTest(t, "file:one?mode=memory&cache=shared"), openTest(t, "file:two?mode=memory&cache=shared")
	mustExec(t, a, "CREATE TABLE t(a)")
	if err := b.Exec("SELECT * FROM t"); err == nil {
		t.Error("two databases are shared")
	}
}

// Connections that share a cache use the same memory from many threads.
func TestSharedMemoryConcurrent(t *testing.T) {
	const name = "file:shared-stress?mode=memory&cache=shared"
	c := openTest(t, name)
	mustExec(t, c, "CREATE TABLE a(n INTEGER, s TEXT); CREATE TABLE b(n INTEGER, s TEXT); INSERT INTO a VALUES(0, ''); INSERT INTO b VALUES(0, '')")
	const each = 200
	// A shared cache's locks fail at once, whatever the busy timeout is.
	retry := func(f func() error) error {
		for {
			err := f()
			var e *Error
			if !errors.As(err, &e) || e.Code&0xff != 6 && e.Code&0xff != 5 { // SQLITE_LOCKED, SQLITE_BUSY.
				return err
			}
			time.Sleep(50 * time.Microsecond)
		}
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			c, err := Open(name)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			table := string("ab"[g%2])
			read, err := c.Prepare("SELECT n, length(s), s FROM " + table)
			if err != nil {
				t.Error(err)
				return
			}
			defer read.Close()
			for range each {
				if g < 4 {
					err = retry(func() error {
						return c.Exec("UPDATE " + table + " SET n = n + 1, s = substr(s || 'xyz', -9000)")
					})
				} else {
					err = retry(func() error {
						defer read.Reset()
						if _, err := read.Step(); err != nil {
							return err
						}
						if int(read.ColumnInt64(1)) != len(read.ColumnText(2)) {
							return fmt.Errorf("read %d bytes, want %d", len(read.ColumnText(2)), read.ColumnInt64(1))
						}
						return nil
					})
				}
				if err != nil {
					t.Errorf("goroutine %d: %v", g, err)
					return
				}
			}
		})
	}
	wg.Wait()
	for _, table := range []string{"a", "b"} {
		if got := queryText(t, c, "SELECT n FROM "+table); got != fmt.Sprint(2*each) {
			t.Errorf("table %s has %s updates, want %d", table, got, 2*each)
		}
	}
	if got := queryText(t, c, "PRAGMA integrity_check"); got != "ok" {
		t.Errorf("integrity check: %s", got)
	}
}

func TestLocOption(t *testing.T) {
	requireSQLite(t)
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skip(err)
	}
	at := time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ options, want string }{
		{"", "UTC"}, {"?_loc=America/New_York", "America/New_York"}, {"?_loc=auto", time.Local.String()},
	} {
		db := openDB(t, filepath.Join(t.TempDir(), "a.db")+c.options)
		dbExec(t, db, "CREATE TABLE t(text DATETIME, number TIMESTAMP, plain TEXT)")
		dbExec(t, db, "INSERT INTO t VALUES(?, ?, ?)", at, at.Unix(), at)
		var text, number time.Time
		var plain string
		if err := db.QueryRow("SELECT * FROM t").Scan(&text, &number, &plain); err != nil {
			t.Fatal(err)
		}
		if !text.Equal(at) || !number.Equal(at) {
			t.Errorf("with %q, read %v and %v, want %v", c.options, text, number, at)
		}
		if number.Location().String() != c.want || c.options != "" && text.Location().String() != c.want {
			t.Errorf("with %q, times are in %v and %v, want %s", c.options, text.Location(), number.Location(), c.want)
		}
		if plain != "2024-07-01 12:00:00+00:00" {
			t.Errorf("with %q, a time is stored as %q", c.options, plain)
		}
	}
}

// Regression test: a read-only transaction's end once made connections
// writable that were opened to always be read-only.
func TestReadOnlyStaysReadOnly(t *testing.T) {
	requireSQLite(t)
	path := filepath.Join(t.TempDir(), "a.db")
	mustExec(t, openTest(t, path), "CREATE TABLE t(a)")
	for _, option := range []string{"_query_only=1", "_pragma=query_only(1)"} {
		db := openDB(t, path+"?"+option)
		db.SetMaxOpenConns(1)
		for i, end := range []func(*sql.Tx) error{(*sql.Tx).Rollback, (*sql.Tx).Commit} {
			tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec("INSERT INTO t VALUES(1)"); err == nil {
				t.Errorf("%s: a read-only transaction wrote", option)
			}
			if err := end(tx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO t VALUES(1)"); err == nil {
				t.Errorf("%s: the connection is writable after transaction %d", option, i)
			}
		}
	}
}
