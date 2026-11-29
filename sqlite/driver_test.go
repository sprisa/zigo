package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func openDB(t testing.TB, name string) *sql.DB {
	t.Helper()
	requireSQLite(t)
	db, err := sql.Open(driverName, name)
	if err != nil {
		t.Fatal(err)
	}
	if name == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func dbExec(t testing.TB, db interface {
	Exec(string, ...any) (sql.Result, error)
}, query string, args ...any) sql.Result {
	t.Helper()
	r, err := db.Exec(query, args...)
	if err != nil {
		t.Fatalf("%.200s: %v", query, err)
	}
	return r
}

func TestDriverValues(t *testing.T) {
	db := openDB(t, ":memory:")
	dbExec(t, db, "CREATE TABLE t(i INTEGER, f REAL, s TEXT, b BLOB, n, at DATETIME, day DATE, unix TIMESTAMP, ok BOOLEAN)")
	at := time.Date(2024, 2, 29, 12, 30, 45, 123456789, time.FixedZone("", 3600))
	r := dbExec(t, db, "INSERT INTO t VALUES(?,?,?,?,?,?,?,?,?)", 1, 1.5, "text", []byte("blob"), nil, at, "2024-02-29", at.UnixMilli(), true)
	if n, _ := r.RowsAffected(); n != 1 {
		t.Errorf("%d rows affected", n)
	}
	if id, _ := r.LastInsertId(); id != 1 {
		t.Errorf("last insert ID %d", id)
	}
	rows, err := db.Query("SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("no rows:", rows.Err())
	}
	got := make([]any, 9)
	dest := make([]any, 9)
	for i := range got {
		dest[i] = &got[i]
	}
	if err := rows.Scan(dest...); err != nil {
		t.Fatal(err)
	}
	if scanned, ok := got[5].(time.Time); !ok || !scanned.Equal(at) {
		t.Errorf("time %v, want %v", got[5], at)
	}
	got[5] = nil
	want := []any{int64(1), 1.5, "text", []byte("blob"), nil, nil,
		time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), time.UnixMilli(at.UnixMilli()).UTC(), true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
	types, err := rows.ColumnTypes()
	if err != nil || types[5].DatabaseTypeName() != "DATETIME" || types[4].DatabaseTypeName() != "" {
		t.Errorf("column types: %v", err)
	}
}

func TestDriverArguments(t *testing.T) {
	db := openDB(t, ":memory:")
	var a, b string
	if err := db.QueryRow("SELECT :x || @y, $x", sql.Named("x", "1"), sql.Named("y", "2"), sql.Named("unused", 3)).Scan(&a, &b); err == nil {
		// $x and :x are different parameters with the same argument.
		if a != "12" || b != "1" {
			t.Errorf("named arguments: %q, %q", a, b)
		}
	} else {
		t.Error(err)
	}
	if err := db.QueryRow("SELECT ?2 || ?1", "a", "b").Scan(&a); err != nil || a != "ba" {
		t.Errorf("numbered parameters: %q, %v", a, err)
	}
	type text string
	if err := db.QueryRow("SELECT ?", text("converted")).Scan(&a); err != nil || a != "converted" {
		t.Errorf("a named type: %q, %v", a, err)
	}
	if err := db.QueryRow("SELECT ? IS NULL", []byte(nil)).Scan(&a); err != nil || a != "1" {
		t.Errorf("nil bytes: %q, %v", a, err)
	}
	for _, c := range []struct {
		query string
		args  []any
	}{
		{"SELECT ?", nil},
		{"SELECT ?", []any{1, 2}},
		{"SELECT ?; SELECT ?", []any{1}},
		{"SELECT :a", []any{sql.Named("b", 1)}},
		{"SELECT ?", []any{struct{}{}}},
	} {
		if rows, err := db.Query(c.query, c.args...); err == nil {
			t.Errorf("Query(%q, %v) succeeded", c.query, c.args)
			rows.Close()
		}
		if _, err := db.Exec(c.query, c.args...); err == nil {
			t.Errorf("Exec(%q, %v) succeeded", c.query, c.args)
		}
		if strings.Contains(c.query, ";") {
			continue
		}
		s, err := db.Prepare(c.query)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Exec(c.args...); err == nil {
			t.Errorf("Prepare(%q), Exec(%v) succeeded", c.query, c.args)
		}
		s.Close()
	}
	// Each statement takes its own arguments.
	dbExec(t, db, "CREATE TABLE t(a, b); INSERT INTO t VALUES(?, ?); INSERT INTO t VALUES(?, 'x'); -- end", 1, 2, 3)
	if err := db.QueryRow("INSERT INTO t VALUES(?, 'y'); SELECT group_concat(a) FROM t WHERE a < ?; -- end", 4, 4).Scan(&a); err != nil || a != "1,3" {
		t.Errorf("several statements: %q, %v", a, err)
	}
	if _, err := db.Query(" -- nothing"); err == nil {
		t.Error("an empty query succeeded")
	}
}

func TestDriverTransactions(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "a.db")+"?_pragma=journal_mode(wal)&_pragma=busy_timeout(0)&_txlock=immediate")
	dbExec(t, db, "CREATE TABLE t(a)")
	count := func() (n int) {
		t.Helper()
		if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, tx, "INSERT INTO t VALUES(1)")
	if _, err := db.Begin(); err == nil {
		t.Error("two immediate transactions began")
	}
	if n := count(); n != 0 {
		t.Errorf("%d rows before the commit", n)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, tx, "INSERT INTO t VALUES(2)")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}

	// Read-only transactions.
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// One that cannot begin must not leave the connection read-only.
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err == nil {
		t.Error("a transaction began inside another")
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO t VALUES(3); COMMIT"); err != nil {
		t.Errorf("the connection stayed read-only: %v", err)
	}
	// Regression test: these once used BEGIN IMMEDIATE when _txlock said so,
	// which a read-only connection cannot. They need no lock for writing.
	blocker, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	tx, err = conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow("SELECT count(*) FROM t").Scan(new(int)); err != nil {
		t.Error(err)
	}
	blocker.Rollback()
	if _, err := tx.Exec("INSERT INTO t VALUES(4)"); err == nil {
		t.Error("a read-only transaction wrote")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO t VALUES(5)"); err != nil {
		t.Errorf("the connection stayed read-only: %v", err)
	}
	if _, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadUncommitted}); err == nil {
		t.Error("a read-uncommitted transaction began")
	}
}

// A commit that fails must not leave the pooled connection in its
// transaction.
func TestDriverFailedCommit(t *testing.T) {
	db := openDB(t, ":memory:")
	dbExec(t, db, "PRAGMA foreign_keys = 1; CREATE TABLE p(id PRIMARY KEY); CREATE TABLE c(p REFERENCES p DEFERRABLE INITIALLY DEFERRED)")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, tx, "INSERT INTO c VALUES(1)")
	if err := tx.Commit(); err == nil {
		t.Fatal("a commit that breaks a foreign key succeeded")
	}
	tx, err = db.Begin()
	if err != nil {
		t.Fatalf("after a failed commit: %v", err)
	}
	tx.Rollback()
}

// One prepared statement can have several sets of rows open in a
// transaction, and run while they are.
func TestDriverNestedRows(t *testing.T) {
	db := openDB(t, ":memory:")
	dbExec(t, db, "CREATE TABLE t(a); INSERT INTO t VALUES(1), (2), (3)")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s, err := tx.Prepare("SELECT a FROM t WHERE a >= ? ORDER BY a")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	outer, err := s.Query(1)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	var got []string
	for outer.Next() {
		var a int
		if err := outer.Scan(&a); err != nil {
			t.Fatal(err)
		}
		inner, err := s.Query(a)
		if err != nil {
			t.Fatal(err)
		}
		for inner.Next() {
			var b int
			if err := inner.Scan(&b); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprint(a, b))
		}
		if err := inner.Err(); err != nil {
			t.Fatal(err)
		}
		dbExec(t, tx, "UPDATE t SET a = a WHERE a = ?", a)
	}
	if want := "1 1,1 2,1 3,2 2,2 3,3 3"; strings.Join(got, ",") != want {
		t.Errorf("got %q, want %q", strings.Join(got, ","), want)
	}
}

func TestDriverReturning(t *testing.T) {
	db := openDB(t, ":memory:")
	dbExec(t, db, "CREATE TABLE t(id INTEGER PRIMARY KEY, a)")
	var id int
	// Closing the rows early must keep the insert.
	if err := db.QueryRow("INSERT INTO t(a) VALUES('x'), ('y') RETURNING id").Scan(&id); err != nil || id != 1 {
		t.Fatalf("RETURNING: %d, %v", id, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&id); err != nil || id != 2 {
		t.Errorf("%d rows, want 2: %v", id, err)
	}
}

// Reused statements must see a changed schema: see TestSchemaChange.
func TestDriverSchemaChange(t *testing.T) {
	db := openDB(t, ":memory:")
	dbExec(t, db, "CREATE TABLE t(a); INSERT INTO t VALUES(1)")
	for i, want := range []string{"a", "a,b", "a,c"} {
		switch i {
		case 1:
			dbExec(t, db, "ALTER TABLE t ADD COLUMN b BOOLEAN DEFAULT 1")
		case 2:
			dbExec(t, db, "ALTER TABLE t RENAME COLUMN b TO c")
		}
		rows, err := db.Query("SELECT * FROM t")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil || strings.Join(columns, ",") != want {
			t.Errorf("columns %v, %v; want %s", columns, err, want)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			if i > 0 && values[1] != true {
				t.Errorf("the new column is %#v, want true", values[1])
			}
		}
		if err := rows.Err(); err != nil {
			t.Error(err)
		}
	}
}

const endless = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) "

func TestDriverCancel(t *testing.T) {
	db := openDB(t, ":memory:")
	for _, c := range []struct {
		name string
		run  func(ctx context.Context) error
	}{
		{"exec", func(ctx context.Context) error {
			_, err := db.ExecContext(ctx, endless+"SELECT count(*) FROM n")
			return err
		}},
		{"first row", func(ctx context.Context) error {
			var n int
			return db.QueryRowContext(ctx, endless+"SELECT count(*) FROM n").Scan(&n)
		}},
		{"later row", func(ctx context.Context) error {
			rows, err := db.QueryContext(ctx, endless+"SELECT i FROM n WHERE i = 1 OR i < 0")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
			}
			return rows.Err()
		}},
		{"many rows", func(ctx context.Context) error {
			rows, err := db.QueryContext(ctx, endless+"SELECT i FROM n")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
			}
			return rows.Err()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			for i := range 20 {
				// From before the statement starts to well after.
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i*i)*20*time.Microsecond)
				start := time.Now()
				err := c.run(ctx)
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("got %v, want a deadline error", err)
				}
				if took := time.Since(start); took > 5*time.Second {
					t.Fatalf("canceling took %v", took)
				}
				// A late interrupt must not reach the next statement.
				var n int
				if err := db.QueryRow("SELECT sum(i) FROM (" + strings.Replace(endless, "FROM n)", "FROM n WHERE i < 1000)", 1) + "SELECT i FROM n)").Scan(&n); err != nil || n != 500500 {
					t.Fatalf("after a canceled query: %d, %v", n, err)
				}
			}
		})
	}
}

// Most servers' queries can be canceled, so this must stay cheap. It once
// also made two channels.
func TestWatchAllocations(t *testing.T) {
	c := openTest(t, ":memory:")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, test := range []struct {
		ctx context.Context
		max float64
	}{{context.Background(), 0}, {ctx, 4}} {
		allocs := testing.AllocsPerRun(100, func() {
			w, err := c.watch(test.ctx)
			if err != nil {
				t.Fatal(err)
			}
			w.stop()
		})
		if allocs > test.max {
			t.Errorf("watching a context allocates %v times, want at most %v", allocs, test.max)
		}
	}
}

// Contexts that are canceled just as statements end must not affect later
// ones. Also a regression test: if the cancellation came first but its
// goroutine ran last, ending the statement once waited forever.
func TestDriverCancelRace(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "a.db"))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 500 {
				ctx, cancel := context.WithCancel(context.Background())
				go cancel()
				var n int
				err := db.QueryRowContext(ctx, "SELECT 1").Scan(&n)
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Errorf("step %d: %v", i, err)
					return
				}
				if err := db.QueryRow("SELECT 2").Scan(&n); err != nil || n != 2 {
					t.Errorf("step %d: after a canceled query: %d, %v", i, n, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestDriverRaw(t *testing.T) {
	db := openDB(t, ":memory:")
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(c any) error {
		return c.(interface{ Raw() *Conn }).Raw().Exec("CREATE TABLE t(a)")
	}); err != nil {
		t.Error(err)
	}
}

// The driver has the usual name for SQLite, which can be replaced, or left
// out, for programs with another driver of that name.
func TestDriverName(t *testing.T) {
	if os.Getenv("ZIGO_SQLITE_DRIVERS") != "" {
		fmt.Printf("drivers: %q\n", sql.Drivers())
		return
	}
	if !slices.Contains(sql.Drivers(), "sqlite3") {
		t.Errorf("drivers are %q, want sqlite3", sql.Drivers())
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	for name, want := range map[string]string{"zigo": `drivers: ["zigo"]`, "": `drivers: []`} {
		cmd := exec.Command("go", "test", "-count=1", "-v", "-run=^TestDriverName$",
			"-ldflags=-X github.com/sprisa/zigo/sqlite.driverName="+name, ".")
		cmd.Env = append(os.Environ(), "ZIGO_SQLITE_DRIVERS=1")
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), want+"\n") {
			t.Errorf("with the name %q, want %s: %v\n%s", name, want, err, out)
		}
	}
}
