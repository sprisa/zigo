package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sprisa/zigo/sqlite/lib"
)

// openAborts opens a database with 100 rows in t(a), where
// zigo_test_abort() makes SQLite abort.
func openAborts(t *testing.T) *Conn {
	t.Helper()
	c := openTest(t, filepath.Join(t.TempDir(), "a.db"))
	addAborts(t, c)
	mustExec(t, c, `CREATE TABLE t(a); WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 100)
		INSERT INTO t SELECT i FROM n`)
	return c
}

func addAborts(t *testing.T, c *Conn) {
	t.Helper()
	if rc := lib.ZigoTestAbort(c.db); rc != 0 {
		t.Fatal(c.error(rc))
	}
}

// mustAbort checks that f panics because SQLite aborted.
func mustAbort(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		if p, ok := recover().(*Panic); !ok {
			t.Errorf("recovered %v, want a *Panic", p)
		}
	}()
	f()
}

// Regression test: after SQLite panicked, the connection could still be
// used, though its memory can be in any state. Now nothing calls SQLite for
// it again. The test checks that by making its handles invalid, so that any
// call would crash.
func TestBrokenConn(t *testing.T) {
	requireSQLite(t)
	for name, abort := range map[string]func(c *Conn, s *Stmt){
		"Conn.Exec": func(c *Conn, s *Stmt) { c.Exec("SELECT zigo_test_abort()") },
		"Stmt.Exec": func(c *Conn, s *Stmt) { s.Exec() },
		"Step":      func(c *Conn, s *Stmt) { s.Step() },
		"later Step": func(c *Conn, s *Stmt) {
			for range 100 {
				s.Step()
			}
		},
		"Table":   func(c *Conn, s *Stmt) { s.Table() },
		"ExecAll": func(c *Conn, s *Stmt) { ExecAll(s, count(100), func(s *Stmt, i int) {}) },
		"Prepare": func(c *Conn, s *Stmt) {
			c.Prepare("SELECT 1 WHERE 1 = zigo_test_abort(1) LIMIT zigo_test_abort()")
			s.Exec()
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := openAborts(t)
			query := "SELECT zigo_test_abort() FROM t"
			if name == "later Step" {
				query = "SELECT CASE WHEN a = 50 THEN zigo_test_abort(a) ELSE a END FROM t"
			}
			s := mustPrepare(t, c, query)
			other := mustPrepare(t, c, "SELECT a, ?1 FROM t")
			if more, err := other.Step(); !more || err != nil {
				t.Fatal(more, err)
			}
			mustPrepare(t, c, "SELECT 1").Close() // One to reuse.
			mustAbort(t, func() { abort(c, s) })

			if !c.broken {
				t.Fatal("the connection is not broken")
			}
			c.db, s.stmt, other.stmt = pointer(8), pointer(8), pointer(8)
			for _, idle := range c.idle {
				idle.stmt = pointer(8)
			}
			check := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, ErrBroken) {
					t.Errorf("%s: %v, want ErrBroken", what, err)
				}
			}
			check("Conn.Exec", c.Exec("SELECT 1"))
			_, err := c.Prepare("SELECT 1")
			check("Prepare", err)
			for _, s := range []*Stmt{s, other} {
				_, err = s.Exec()
				check("Stmt.Exec", err)
				s.Reset()
				_, err = s.Step()
				check("Step", err)
				_, err = s.Table()
				check("Table", err)
				_, err = ExecAll(s, count(3), func(*Stmt, int) {})
				check("ExecAll", err)
			}
			other.ParamIndex("?1")
			other.names, other.declTypes = nil, nil
			other.columnNames()
			other.columnDeclTypes()
			if c.AutoCommit() {
				t.Error("AutoCommit is true")
			}
			c.Interrupt()
			s.Close()
			if err := c.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			other.Close() // After its connection.
			check("Conn.Exec after Close", c.Exec("SELECT 1"))
		})
	}
}

// A panic in the caller's own code does not break a connection.
func TestOtherPanicsDoNotBreakConn(t *testing.T) {
	c := openAborts(t)
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?)")
	defer s.Close()
	func() {
		defer func() { recover() }()
		ExecAll(s, count(100), func(s *Stmt, i int) {
			if i == 70 {
				panic("mine")
			}
		})
	}()
	if _, err := s.Exec(); err != nil || c.broken {
		t.Errorf("after another panic: %v, broken is %v", err, c.broken)
	}
}

// Regression test: database/sql kept connections that SQLite had panicked
// on, and gave them to later queries.
func TestBrokenConnIsNotReused(t *testing.T) {
	requireSQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// After these panic, database/sql never takes the connection back, so it
	// still counts towards the most that can be open.
	lost := map[string]bool{"a prepared statement": true, "Query": true}
	for name, abort := range map[string]func(t *testing.T, db *sql.DB){
		"Exec": func(t *testing.T, db *sql.DB) {
			mustAbort(t, func() { db.Exec("SELECT zigo_test_abort()") })
		},
		"a prepared statement": func(t *testing.T, db *sql.DB) {
			s, err := db.Prepare("SELECT zigo_test_abort()")
			if err != nil {
				t.Fatal(err)
			}
			mustAbort(t, func() { s.Exec() })
			s.Close()
		},
		"Query": func(t *testing.T, db *sql.DB) {
			mustAbort(t, func() { db.Query("SELECT zigo_test_abort()") })
		},
		"a transaction": func(t *testing.T, db *sql.DB) {
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			mustAbort(t, func() { tx.Exec("SELECT zigo_test_abort()") })
			if _, err := tx.Exec("SELECT 1"); !errors.Is(err, ErrBroken) {
				t.Errorf("after a panic in the transaction: %v", err)
			}
			if err := tx.Rollback(); !errors.Is(err, ErrBroken) {
				t.Errorf("rolling back: %v", err)
			}
		},
		"rows": func(t *testing.T, db *sql.DB) {
			rows, err := db.Query("SELECT CASE WHEN a = 50 THEN zigo_test_abort() ELSE a END FROM t")
			if err != nil {
				t.Fatal(err)
			}
			mustAbort(t, func() {
				for rows.Next() {
				}
			})
			rows.Close()
		},
		"a connection": func(t *testing.T, db *sql.DB) {
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			mustAbort(t, func() { conn.ExecContext(ctx, "SELECT zigo_test_abort()") })
			conn.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.db")
			c := openTest(t, path+"?_journal=wal")
			mustExec(t, c, "CREATE TABLE t(a); INSERT INTO t VALUES(1), (50), (3)")
			db := openDB(t, path)
			db.SetMaxOpenConns(2)
			raw := func() (c *Conn) {
				t.Helper()
				conn, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if err := conn.Raw(func(d any) error {
					c = d.(interface{ Raw() *Conn }).Raw()
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				return c
			}
			first := raw()
			addAborts(t, first)
			abort(t, db)
			if !first.broken {
				t.Fatal("the connection is not broken")
			}
			if raw() == first {
				t.Fatal("the broken connection is used again")
			}
			var n int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n); err != nil || n != 3 {
				t.Errorf("a new connection read %d, %v", n, err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO t VALUES(4)"); err != nil {
				t.Errorf("a new connection wrote: %v", err)
			}
			want := 1
			if lost[name] {
				want = 2
			}
			if got := db.Stats().OpenConnections; got != want {
				t.Errorf("%d connections are open, want %d", got, want)
			}
		})
	}
}

// Regression test: after a panic, nothing stopped the goroutine that
// interrupts a query whose context is canceled.
func TestBrokenConnStopsInterrupting(t *testing.T) {
	c := openAborts(t)
	conn := &driverConn{c: c}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mustAbort(t, func() { conn.QueryContext(ctx, "SELECT zigo_test_abort() FROM t", nil) })
	cancel()
	var counts []uint32
	for range 5 {
		time.Sleep(20 * time.Millisecond)
		counts = append(counts, c.interrupts.Load())
	}
	if slices.Max(counts[1:]) != slices.Min(counts[1:]) {
		t.Errorf("it is still being interrupted: %v", counts)
	}
}
