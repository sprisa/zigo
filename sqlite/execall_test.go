package sqlite

import (
	"errors"
	"fmt"
	"iter"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sprisa/zigo/sqlite/lib"
)

// count yields 0 to n-1.
func count(n int) iter.Seq[int] {
	return func(yield func(int) bool) {
		for i := range n {
			if !yield(i) {
				return
			}
		}
	}
}

// contents returns everything in table t, as text.
func contents(t testing.TB, c *Conn) []string {
	t.Helper()
	s := mustPrepare(t, c, "SELECT * FROM t ORDER BY rowid")
	defer s.Close()
	var rows []string
	for {
		more, err := s.Step()
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			return rows
		}
		var row strings.Builder
		for i := range s.NumColumns() {
			fmt.Fprintf(&row, "%d:%q ", s.ColumnType(i), s.ColumnText(i))
		}
		rows = append(rows, row.String())
	}
}

// ExecAll does the same as calling Exec in a loop, with any types and sizes,
// and any number of rows. Some rows reuse parameters, and the bytes of
// blobs.
func TestExecAllMatchesExec(t *testing.T) {
	requireSQLite(t)
	var buf []byte
	bind := func(s *Stmt, i int) {
		rng := rand.New(rand.NewPCG(uint64(i), 1))
		for p := 1; p <= s.NumParams(); p++ {
			size := rng.IntN(50)
			switch rng.IntN(30) {
			case 0:
				size = rng.IntN(5000)
			case 1:
				size = rng.IntN(200_000)
			}
			switch rng.IntN(8) {
			case 0:
				s.BindNull(p)
			case 1:
				s.BindInt64(p, int64(rng.Uint64()))
			case 2:
				s.BindFloat(p, rng.NormFloat64())
			case 3:
				s.BindText(p, strings.Repeat("é", size))
			case 4:
				s.BindBlob(p, nil)
			case 5: // Keep the last row's value, unless it is a blob.
				if v := s.params[p-1]; v.typ == Blob {
					s.BindText(p, "was a blob")
				}
			default:
				if p == 1 {
					// Rows share this buffer.
					buf = append(buf[:0], make([]byte, size)...)
					for j := range buf {
						buf[j] = byte(i + j)
					}
					s.BindBlob(p, buf)
				} else {
					s.BindText(p, fmt.Sprint("text ", i, p))
				}
			}
			if i%37 == 0 {
				runtime.GC()
			}
		}
	}
	for _, n := range []int{0, 1, 2, 63, 64, 65, 128, 300} {
		a, b := openTest(t, ":memory:"), openTest(t, ":memory:")
		var want, got Result
		for _, c := range []*Conn{a, b} {
			mustExec(t, c, "CREATE TABLE t(a, b, c, d); BEGIN")
			s := mustPrepare(t, c, "INSERT INTO t VALUES(?, ?, ?, ?)")
			s.BindText(4, "before the first row")
			if c == a {
				for i := range n {
					bind(s, i)
					r, err := s.Exec()
					if err != nil {
						t.Fatal(err)
					}
					want.LastInsertRowID = r.LastInsertRowID
					want.Changes += r.Changes
				}
			} else {
				var err error
				if got, err = ExecAll(s, count(n), bind); err != nil {
					t.Fatal(err)
				}
			}
			s.Close()
			mustExec(t, c, "COMMIT")
		}
		if got != want {
			t.Errorf("%d rows: the result is %+v, want %+v", n, got, want)
		}
		if got, want := contents(t, b), contents(t, a); !slices.Equal(got, want) {
			t.Errorf("%d rows: the tables are different", n)
		}
	}
}

// When a row fails, every row before it has run, and none after it.
func TestExecAllErrors(t *testing.T) {
	requireSQLite(t)
	const rows = 200
	for _, bad := range []int{0, 1, 62, 63, 64, 65, 128, rows - 1} {
		for _, kind := range []string{"constraint", "parameter", "too long", "closed"} {
			c := openTest(t, filepath.Join(t.TempDir(), "a.db")+"?_synchronous=off")
			mustExec(t, c, "CREATE TABLE t(a CHECK(a IS NOT 'bad'))")
			s := mustPrepare(t, c, "INSERT INTO t VALUES(?)")
			if kind == "too long" {
				lib.Limit(c.db, 0, 1000) // SQLITE_LIMIT_LENGTH.
			}
			result, err := ExecAll(s, count(rows), func(s *Stmt, i int) {
				s.BindInt64(1, int64(i))
				if i != bad {
					return
				}
				switch kind {
				case "constraint":
					s.BindText(1, "bad")
				case "parameter":
					s.BindInt64(2, 1)
				case "too long":
					s.BindText(1, strings.Repeat("x", 2000))
				case "closed":
					s.Close()
				}
			})
			want := bad
			if kind == "closed" {
				want = bad / 64 * 64 // The rest cannot run.
			}
			var rowErr *RowError
			if !errors.As(err, &rowErr) || rowErr.Row != want {
				t.Fatalf("%s at row %d: %v, want it for row %d", kind, bad, err, want)
			}
			var e *Error
			switch kind {
			case "constraint":
				if !errors.As(err, &e) || e.Code != 275 || !strings.Contains(e.Message, "CHECK constraint failed") {
					t.Errorf("%s at row %d: %v", kind, bad, err)
				}
			case "too long":
				if !errors.As(err, &e) || e.Code != 18 {
					t.Errorf("%s at row %d: %v", kind, bad, err)
				}
			case "parameter":
				if !strings.Contains(err.Error(), "there is no parameter 2") {
					t.Errorf("%s at row %d: %v", kind, bad, err)
				}
			case "closed":
				if !errors.Is(err, ErrClosed) {
					t.Errorf("%s at row %d: %v", kind, bad, err)
				}
			}
			if result.Changes != int64(want) || result.LastInsertRowID != int64(want) {
				t.Errorf("%s at row %d: the result is %+v, want %d for both", kind, bad, result, want)
			}
			if got := queryText(t, c, "SELECT count(*) || ' ' || coalesce(max(a), -1) FROM t"); got != fmt.Sprint(want, want-1) {
				t.Errorf("%s at row %d: the table's rows and last value are %s", kind, bad, got)
			}
			if kind == "closed" {
				if _, err := ExecAll(s, count(1), func(*Stmt, int) {}); !errors.Is(err, ErrClosed) {
					t.Errorf("a closed statement: %v", err)
				}
				continue
			}
			// The statement still works.
			s.ClearBindings()
			if _, err := ExecAll(s, count(3), func(s *Stmt, i int) { s.BindInt64(1, 7) }); err != nil {
				t.Errorf("after %s at row %d: %v", kind, bad, err)
			}
			s.Close()
		}
	}
}

// In a transaction, the rows before one that failed can be rolled back.
func TestExecAllTransaction(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a UNIQUE); BEGIN")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?)")
	defer s.Close()
	_, err := ExecAll(s, count(100), func(s *Stmt, i int) { s.BindInt64(1, int64(i%90)) })
	if err == nil || err.Error() != "row 90: sqlite: UNIQUE constraint failed: t.a (2067)" {
		t.Errorf("the error is %v", err)
	}
	mustExec(t, c, "ROLLBACK")
	if got := queryText(t, c, "SELECT count(*) FROM t"); got != "0" {
		t.Errorf("%s rows are left", got)
	}
}

func TestExecAllChanges(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, `CREATE TABLE t(a); INSERT INTO t VALUES(1), (1), (2);
		CREATE TABLE log(a); CREATE TRIGGER logged AFTER UPDATE ON t BEGIN INSERT INTO log VALUES(new.a), (new.a); END`)
	for _, test := range []struct {
		query string
		rows  int
		want  int64
	}{
		// Rows 1 and 2 each change some, and the trigger's do not count.
		{"UPDATE t SET a = a WHERE a = ?", 100, 3},
		// These come after statements that changed rows.
		{"SELECT a FROM t WHERE a = ?", 100, 0},
		{"UPDATE t SET a = a WHERE a = ? + 1000", 10, 0},
		{"INSERT INTO t VALUES(? + 500) RETURNING a", 70, 70},
		{"DELETE FROM t WHERE a = ? + 500", 70, 70},
	} {
		// SQLite remembers these 2 changes until another statement has some.
		mustExec(t, c, "INSERT INTO log VALUES(1), (2)")
		s := mustPrepare(t, c, test.query)
		result, err := ExecAll(s, count(test.rows), func(s *Stmt, i int) { s.BindInt64(1, int64(i)) })
		if err != nil || result.Changes != test.want {
			t.Errorf("%s: %+v, %v; want %d changes", test.query, result, err, test.want)
		}
		s.Close()
	}
	// No parameters, and more than fit in a batch.
	s := mustPrepare(t, c, "INSERT INTO t VALUES(1)")
	if result, err := ExecAll(s, count(100), func(*Stmt, int) {}); err != nil || result.Changes != 100 {
		t.Errorf("without parameters: %+v, %v", result, err)
	}
	s.Close()
	s = mustPrepare(t, c, "INSERT INTO log SELECT 1 WHERE -1 NOT IN (?"+strings.Repeat(", ?", 2*maxBatchCells)+")")
	result, err := ExecAll(s, count(10), func(s *Stmt, i int) {
		for p := range s.NumParams() {
			s.BindInt64(p+1, int64(i))
		}
	})
	if err != nil || result.Changes != 10 {
		t.Errorf("with many parameters: %+v, %v", result, err)
	}
	s.Close()
}

// Rows with a lot of data do not wait for others, so they do not all take up
// memory. That includes their own blobs, without copies.
func TestExecAllLargeRows(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a)")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?)")
	defer s.Close()
	ran := mustPrepare(t, c, "SELECT count(*) FROM t")
	defer ran.Close()
	check := func(size, most int) {
		t.Helper()
		mustExec(t, c, "DELETE FROM t")
		buf := make([]byte, size)
		_, err := ExecAll(s, count(100), func(s *Stmt, i int) {
			if i%2 == 0 {
				s.BindBlob(1, buf)
			} else {
				s.BindText(1, string(buf))
			}
			ran.Reset()
			if _, err := ran.Step(); err != nil {
				t.Error(err)
			}
			if waiting := i - int(ran.ColumnInt64(0)); waiting > most {
				t.Errorf("%d rows of %d bytes are waiting, want at most %d", waiting, size, most)
			}
		})
		if err != nil {
			t.Error(err)
		}
	}
	check(maxBufSize+1, 0)
	check(maxBufSize/4, 4)
	check(10, 63)
}

// Regression test: SQLite forgets an interrupt between two statements, where
// these are.
func TestExecAllInterrupt(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a)")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?)")
	defer s.Close()
	interrupted := func(err error) bool {
		var e *Error
		return errors.As(err, &e) && e.Code == codeInterrupt && e.Message == "interrupted"
	}
	for _, at := range []int{0, 10, 64, 130} {
		mustExec(t, c, "DELETE FROM t")
		calls := 0
		_, err := ExecAll(s, count(1000), func(s *Stmt, i int) {
			calls++
			s.BindInt64(1, int64(i))
			if i == at {
				c.Interrupt()
			}
		})
		var rowErr *RowError
		if !interrupted(err) || !errors.As(err, &rowErr) {
			t.Fatalf("interrupted at row %d: %v", at, err)
		}
		if got := queryText(t, c, "SELECT count(*) FROM t"); got != fmt.Sprint(rowErr.Row) || rowErr.Row > at {
			t.Errorf("interrupted at row %d: %s rows ran, and the error is for row %d", at, got, rowErr.Row)
		}
		if calls > at+64 {
			t.Errorf("interrupted at row %d: bind was called %d times", at, calls)
		}
	}
	// An earlier one has no effect.
	c.Interrupt()
	if _, err := ExecAll(s, count(100), func(s *Stmt, i int) {}); err != nil {
		t.Errorf("after an earlier interrupt: %v", err)
	}
	// From another goroutine, at any time.
	for i := range 20 {
		timer := time.AfterFunc(time.Duration(i)*100*time.Microsecond+time.Millisecond, c.Interrupt)
		start := time.Now()
		_, err := ExecAll(s, count(1<<40), func(s *Stmt, i int) {
			if time.Since(start) > 10*time.Second {
				panic("it was not interrupted")
			}
		})
		if !interrupted(err) {
			t.Errorf("interrupted at any time: %v", err)
		}
		timer.Stop()
		mustExec(t, c, "DELETE FROM t")
	}
}

// After a panic in rows or bind, the statement and connection still work.
func TestExecAllPanic(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a)")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?)")
	defer s.Close()
	for _, at := range []int{0, 5, 100} {
		mustExec(t, c, "DELETE FROM t")
		func() {
			defer func() {
				if recover() != "stop" {
					t.Error("it did not panic")
				}
			}()
			ExecAll(s, count(200), func(s *Stmt, i int) {
				if s.BindInt64(1, int64(i)); i == at {
					panic("stop")
				}
			})
		}()
		if got := queryText(t, c, "SELECT count(*) FROM t"); got != fmt.Sprint(at/64*64) {
			t.Errorf("after a panic at row %d, %s rows had run", at, got)
		}
		if _, err := ExecAll(s, count(10), func(s *Stmt, i int) { s.BindInt64(1, int64(i)) }); err != nil {
			t.Error(err)
		}
	}
	// Using the statement in bind is allowed, if unusual.
	mustExec(t, c, "DELETE FROM t")
	_, err := ExecAll(s, count(100), func(s *Stmt, i int) {
		s.BindInt64(1, int64(i))
		if _, err := s.Exec(); err != nil {
			t.Error(err)
		}
	})
	if got := queryText(t, c, "SELECT count(*) || ' ' || sum(a) FROM t"); err != nil || got != "200 9900" {
		t.Errorf("with Exec in bind: %s, %v", got, err)
	}
}

// After a call, SQLite must not have the addresses of parameters, which are
// in Go's memory.
func TestExecForgetsParameters(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a UNIQUE, b)")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?, ?)")
	defer s.Close()
	check := func(when string) {
		t.Helper()
		p := lib.ExpandedSql(s.stmt)
		defer lib.Free(pointer(p))
		if got := goString(p); got != "INSERT INTO t VALUES(NULL, NULL)" {
			t.Errorf("after %s, SQLite has %s", when, got)
		}
	}
	bind := func(s *Stmt, i int) {
		s.BindText(1, "text")
		s.BindBlob(2, []byte("blob"))
	}
	bind(s, 0)
	if _, err := s.Exec(); err != nil {
		t.Fatal(err)
	}
	check("Exec")
	if _, err := s.Exec(); err == nil {
		t.Error("a duplicate succeeded")
	}
	check("Exec with an error")
	if _, err := ExecAll(s, count(10), bind); err == nil {
		t.Error("a duplicate succeeded")
	}
	check("ExecAll with an error")
	mustExec(t, c, "DELETE FROM t")
	if _, err := ExecAll(s, count(1), bind); err != nil {
		t.Error(err)
	}
	check("ExecAll")
}

// The number of allocations does not depend on the number of rows.
func TestExecAllAllocations(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a, b, c); BEGIN")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?, ?, ?)")
	defer s.Close()
	blob := make([]byte, 100)
	allocs := testing.AllocsPerRun(5, func() {
		if _, err := ExecAll(s, count(10000), func(s *Stmt, i int) {
			s.BindInt64(1, int64(i))
			s.BindText(2, "text")
			s.BindBlob(3, blob)
		}); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 40 {
		t.Errorf("inserting 10,000 rows allocates %v times", allocs)
	}
}
