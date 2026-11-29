package sqlite

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if path := os.Getenv("ZIGO_SQLITE_WRITER"); path != "" {
		writerProcess(path)
		return
	}
	os.Exit(m.Run())
}

func requireSQLite(t testing.TB) {
	t.Helper()
	if !Available() {
		t.Skip("zigo does not support this platform")
	}
}

func openTest(t testing.TB, name string) *Conn {
	t.Helper()
	requireSQLite(t)
	c, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func mustExec(t testing.TB, c *Conn, query string) {
	t.Helper()
	if err := c.Exec(query); err != nil {
		t.Fatalf("%.200s: %v", query, err)
	}
}

func mustPrepare(t testing.TB, c *Conn, query string) *Stmt {
	t.Helper()
	s, err := c.Prepare(query)
	if err != nil {
		t.Fatalf("%.200s: %v", query, err)
	}
	return s
}

// queryText returns the first column of a query's only row.
func queryText(t testing.TB, c *Conn, query string) string {
	t.Helper()
	s := mustPrepare(t, c, query)
	defer s.Close()
	if more, err := s.Step(); !more || err != nil {
		t.Fatalf("%s: %v, %v", query, more, err)
	}
	text := s.ColumnText(0)
	if more, err := s.Step(); more || err != nil {
		t.Fatalf("%s, second row: %v, %v", query, more, err)
	}
	return text
}

func TestUnsupported(t *testing.T) {
	if Available() {
		t.Skip("this platform is supported")
	}
	if _, err := Open(":memory:"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Open returned %v, want ErrUnsupported", err)
	}
}

func TestTypes(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, "SELECT ?1, typeof(?1)")
	defer s.Close()
	for _, v := range []struct {
		bind func()
		typ  Type
		name string
		text string
	}{
		{func() { s.BindInt64(1, math.MinInt64) }, Integer, "integer", "-9223372036854775808"},
		{func() { s.BindInt64(1, math.MaxInt64) }, Integer, "integer", "9223372036854775807"},
		{func() { s.BindBool(1, true) }, Integer, "integer", "1"},
		{func() { s.BindFloat(1, -1.5e-300) }, Float, "real", "-1.5e-300"},
		{func() { s.BindFloat(1, math.Inf(1)) }, Float, "real", "+Inf"},
		{func() { s.BindFloat(1, math.NaN()) }, Null, "null", ""}, // SQLite has no NaN.
		{func() { s.BindText(1, "héllo\x00世界") }, Text, "text", "héllo\x00世界"},
		{func() { s.BindText(1, "") }, Text, "text", ""},
		{func() { s.BindBlob(1, []byte{0, 1, 255}) }, Blob, "blob", "\x00\x01\xff"},
		{func() { s.BindBlob(1, []byte{}) }, Blob, "blob", ""},
		{func() { s.BindNull(1) }, Null, "null", ""},
	} {
		s.Reset()
		v.bind()
		if more, err := s.Step(); !more || err != nil {
			t.Fatal(more, err)
		}
		if s.ColumnType(0) != v.typ || s.ColumnText(0) != v.text || s.ColumnText(1) != v.name {
			t.Errorf("got type %d, %q, %s; want type %d, %q, %s",
				s.ColumnType(0), s.ColumnText(0), s.ColumnText(1), v.typ, v.text, v.name)
		}
	}
}

func TestParameterErrors(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, "SELECT :a, @b, $c")
	defer s.Close()
	if s.ParamIndex(":a") != 1 || s.ParamIndex("@b") != 2 || s.ParamIndex("$c") != 3 || s.ParamIndex("a") != 0 {
		t.Error("ParamIndex is wrong")
	}
	for _, i := range []int{0, -1, 4} {
		s.ClearBindings()
		s.BindText(i, "x")
		if _, err := s.Step(); err == nil {
			t.Errorf("setting parameter %d succeeded", i)
		}
		if _, err := s.Exec(); err == nil {
			t.Errorf("setting parameter %d succeeded", i)
		}
	}
	s.ClearBindings()
	if more, err := s.Step(); !more || err != nil {
		t.Errorf("after ClearBindings: %v, %v", more, err)
	}
}

// Batches of every size return the same rows, in order, whether their
// contents fit the buffer, leave a row for the next batch, or are too large
// for any buffer.
func TestBatches(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(id INTEGER PRIMARY KEY, a TEXT, b BLOB, n)")
	sizes := []int{0, 1, 10, 100, minBufSize - 1, minBufSize, minBufSize + 1, 5000, maxBufSize - 1, maxBufSize, maxBufSize + 1, 300_000}
	rng := rand.New(rand.NewPCG(1, 2))
	const rows = 2000
	content := func(i int) (string, []byte, int) {
		r := rand.New(rand.NewPCG(uint64(i), 7))
		pick := func() int {
			if r.IntN(50) != 0 {
				return r.IntN(40)
			}
			return sizes[r.IntN(len(sizes))]
		}
		return strings.Repeat(string(rune('a'+i%26)), pick()), bytes.Repeat([]byte{byte(i)}, pick()), r.IntN(3)
	}
	mustExec(t, c, "BEGIN")
	ins := mustPrepare(t, c, "INSERT INTO t VALUES(?,?,?,?)")
	for i := range rows {
		a, b, n := content(i)
		ins.BindInt64(1, int64(i))
		ins.BindText(2, a)
		ins.BindBlob(3, b)
		if n == 0 {
			ins.BindNull(4)
		} else {
			ins.BindFloat(4, float64(i)/4)
		}
		if r, err := ins.Exec(); err != nil || r.LastInsertRowID != int64(i) || r.Changes != 1 {
			t.Fatalf("insert %d: %+v, %v", i, r, err)
		}
	}
	ins.Close()
	mustExec(t, c, "COMMIT")

	s := mustPrepare(t, c, "SELECT id, a, b, n FROM t ORDER BY id")
	defer s.Close()
	for run := range 20 {
		s.Reset()
		stop := rows
		if run%2 == 1 {
			stop = rng.IntN(rows) // Leave some rows unread.
		}
		for i := range stop {
			if more, err := s.Step(); !more || err != nil {
				t.Fatalf("run %d, row %d: %v, %v", run, i, more, err)
			}
			a, b, n := content(i)
			if s.ColumnInt64(0) != int64(i) || s.ColumnText(1) != a || !bytes.Equal(s.ColumnRaw(2), b) ||
				(n == 0) != (s.ColumnType(3) == Null) || n != 0 && s.ColumnFloat(3) != float64(i)/4 {
				t.Fatalf("run %d, row %d is wrong: id %d, %d and %d bytes, type %d", run, i,
					s.ColumnInt64(0), len(s.ColumnText(1)), len(s.ColumnRaw(2)), s.ColumnType(3))
			}
		}
		if stop == rows {
			for range 3 {
				if more, err := s.Step(); more || err != nil {
					t.Fatalf("after the last row: %v, %v", more, err)
				}
			}
		}
	}
}

// A batch's rows come before the error that ended it.
func TestErrorAfterRows(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 100)
		SELECT i, CASE WHEN i = 60 THEN abs(-9223372036854775807 - 1) ELSE i END FROM n`)
	defer s.Close()
	for range 2 {
		for i := 1; i < 60; i++ {
			if more, err := s.Step(); !more || err != nil || s.ColumnInt64(0) != int64(i) {
				t.Fatalf("row %d: %v, %v", i, more, err)
			}
		}
		for range 2 {
			more, err := s.Step()
			var e *Error
			if more || !errors.As(err, &e) || !strings.Contains(e.Message, "integer overflow") {
				t.Fatalf("after 59 rows: %v, %v; want an integer overflow", more, err)
			}
			// Another statement must not change the error.
			mustExec(t, c, "SELECT 1")
		}
		s.Reset()
	}
}

// A slow query's rows arrive one by one, not at the end of a batch.
func TestSlowRows(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 3000000)
		SELECT i FROM n WHERE i % 100000 = 0`)
	defer s.Close()
	for range 30 {
		if more, err := s.Step(); !more || err != nil {
			t.Fatal(more, err)
		}
		if s.batchRows > 4 {
			t.Fatalf("fetching %d slow rows at a time", s.batchRows)
		}
	}
}

// Regression test: SQLite prepares a statement again if the schema changed,
// which can change its columns. A reused statement once returned the old
// ones.
func TestSchemaChange(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a INTEGER); INSERT INTO t VALUES(1), (2)")
	check := func(want string) {
		t.Helper()
		s := mustPrepare(t, c, "SELECT * FROM t")
		defer s.Close()
		var got []string
		for {
			more, err := s.Step()
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				break
			}
			for i := range s.NumColumns() {
				got = append(got, s.ColumnName(i)+"="+s.ColumnText(i))
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check("a=1 a=2")
	mustExec(t, c, "ALTER TABLE t ADD COLUMN b TEXT DEFAULT 'x'")
	check("a=1 b=x a=2 b=x")
	mustExec(t, c, "ALTER TABLE t RENAME COLUMN b TO c")
	check("a=1 c=x a=2 c=x")
	mustExec(t, c, "ALTER TABLE t DROP COLUMN c")
	check("a=1 a=2")
	mustExec(t, c, "DELETE FROM t; ALTER TABLE t ADD COLUMN d")
	check("")
	s := mustPrepare(t, c, "SELECT * FROM t")
	defer s.Close()
	s.Step()
	if s.NumColumns() != 2 {
		t.Errorf("%d columns without rows, want 2", s.NumColumns())
	}
}

func TestStatementReuse(t *testing.T) {
	c := openTest(t, ":memory:")
	a := mustPrepare(t, c, "SELECT ?")
	b := mustPrepare(t, c, "SELECT ?")
	if a == b {
		t.Fatal("one statement is in use twice")
	}
	a.BindText(1, "secret")
	if more, err := a.Step(); !more || err != nil {
		t.Fatal(more, err)
	}
	a.Close()
	a.Close() // Must not add it for reuse twice.
	again := mustPrepare(t, c, "SELECT ?")
	if again != a {
		t.Error("the closed statement was not reused")
	}
	if more, err := again.Step(); !more || err != nil || again.ColumnType(0) != Null {
		t.Errorf("a reused statement kept its parameter: %v, %v", more, err)
	}
	another := mustPrepare(t, c, "SELECT ?")
	if another == again || another == b {
		t.Error("one statement is in use twice")
	}
	for _, s := range []*Stmt{b, again, another} {
		s.Close()
	}
	for i := range 3 * defaultMaxIdle {
		mustPrepare(t, c, fmt.Sprintf("SELECT %d", i)).Close()
	}
	if len(c.idle) != defaultMaxIdle {
		t.Errorf("%d statements kept, want %d", len(c.idle), defaultMaxIdle)
	}
	if _, err := b.Step(); !errors.Is(err, ErrClosed) {
		t.Errorf("a closed statement returned %v", err)
	}
}

func TestScripts(t *testing.T) {
	c := openTest(t, ":memory:")
	for _, query := range []string{"", " ;; ", "-- comment", "/* comment */ ; -- more\n"} {
		mustExec(t, c, query)
		if _, err := c.Prepare(query); err == nil {
			t.Errorf("Prepare(%q) succeeded", query)
		}
	}
	if got := queryText(t, c, "/* before */ SELECT 'a;b' -- after\n ; /* end */"); got != "a;b" {
		t.Errorf("got %q", got)
	}
	for _, query := range []string{"SELECT 1; SELECT 2", "SELECT 1; nonsense", "SELECT 1\x00; SELECT 2", "nonsense"} {
		if _, err := c.Prepare(query); err == nil {
			t.Errorf("Prepare(%q) succeeded", query)
		}
	}
	err := c.Exec("CREATE TABLE t(a); INSERT INTO t VALUES(1); INSERT INTO missing VALUES(1); INSERT INTO t VALUES(2)")
	if err == nil || queryText(t, c, "SELECT count(*) FROM t") != "1" {
		t.Errorf("a script did not stop at its error: %v", err)
	}

	// Regression test: each statement once copied the rest of the script,
	// so this would copy 900 GB.
	script := "BEGIN;" + strings.Repeat("INSERT INTO t VALUES('"+strings.Repeat("x", 400)+"');\n", 64_000) + "COMMIT"
	start := time.Now()
	mustExec(t, c, script)
	if got := queryText(t, c, "SELECT count(*) FROM t"); got != "64001" {
		t.Errorf("%s rows, want 64001", got)
	}
	t.Logf("%d MB script: %v", len(script)>>20, time.Since(start))
}

func TestErrors(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a UNIQUE); INSERT INTO t VALUES(1)")
	var e *Error
	if err := c.Exec("INSERT INTO t VALUES(1)"); !errors.As(err, &e) || e.Code != 2067 || !strings.Contains(e.Message, "t.a") {
		t.Errorf("a duplicate: %v", err)
	}
	if err := c.Exec("SELEC 1"); !errors.As(err, &e) || e.Code != 1 || !strings.Contains(e.Message, "syntax error") {
		t.Errorf("a syntax error: %v", err)
	}
	if _, err := Open(filepath.Join(t.TempDir(), "missing", "a.db")); !errors.As(err, &e) || e.Code&0xff != 14 {
		t.Errorf("opening a file in a missing directory: %v", err)
	}
	closed, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if err := closed.Close(); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	if err := closed.Exec("SELECT 1"); !errors.Is(err, ErrClosed) {
		t.Errorf("using a closed connection: %v", err)
	}
	closed.Interrupt()
}

// Regression test: Interrupt once used the connection without a lock, so it
// could use it while, or after, Close freed it.
func TestInterruptDuringClose(t *testing.T) {
	requireSQLite(t)
	for range 100 {
		c, err := Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 20 {
					c.Interrupt()
				}
			})
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		wg.Wait()
	}
}

// What SQLite is built with works, including its use of libc's math, time
// and file functions.
func TestFeatures(t *testing.T) {
	c := openTest(t, filepath.Join(t.TempDir(), "a.db"))
	for _, q := range []struct{ query, want string }{
		{"SELECT sqlite_version()", "3.54.1"},
		{"PRAGMA journal_mode = wal", "wal"},
		{"SELECT json_extract('{\"a\":[1,{\"b\":\"x\"}]}', '$.a[1].b')", "x"},
		{"SELECT printf('%.3f %5d %s', 3.14159, 42, 'ok')", "3.142    42 ok"},
		{"SELECT round(sqrt(2) + sin(1) + ln(10) + pow(2, 0.5), 6)", "5.972483"},
		{"SELECT strftime('%Y-%m-%d %H:%M:%f', 1700000000.5, 'unixepoch')", "2023-11-14 22:13:20.500"},
		{"SELECT strftime('%s', 'now') - " + fmt.Sprint(time.Now().Unix()) + " BETWEEN -5 AND 5", "1"},
		{"SELECT length(datetime('now', 'localtime'))", "19"},
		{"SELECT upper(hex(zeroblob(4)))", "00000000"},
	} {
		if got := queryText(t, c, q.query); got != q.want {
			t.Errorf("%s: got %q, want %q", q.query, got, q.want)
		}
	}
	mustExec(t, c, `
		CREATE VIRTUAL TABLE docs USING fts5(body);
		INSERT INTO docs VALUES('the quick brown fox'), ('lazy dogs sleep');
		CREATE VIRTUAL TABLE boxes USING rtree(id, x0, x1, y0, y1);
		INSERT INTO boxes VALUES(1, 0, 10, 0, 10), (2, 20, 30, 20, 30);`)
	if got := queryText(t, c, "SELECT highlight(docs, 0, '[', ']') FROM docs WHERE docs MATCH 'quick'"); got != "the [quick] brown fox" {
		t.Errorf("FTS5: %q", got)
	}
	if got := queryText(t, c, "SELECT id FROM boxes WHERE x0 >= 15"); got != "2" {
		t.Errorf("R-tree: %q", got)
	}
	// Sorting more than the cache holds spills to temporary files. SQLite
	// asks for threads, which libc refuses, and sorts without them.
	mustExec(t, c, "PRAGMA threads = 4; PRAGMA cache_size = 10")
	if got := queryText(t, c, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 400000)
		SELECT printf('%08d', i*7919%400009) || hex(zeroblob(20)) FROM n ORDER BY 1 DESC LIMIT 1`); !strings.HasPrefix(got, "00400008") {
		t.Errorf("a large sort: %q", got)
	}
	if got := queryText(t, c, "PRAGMA integrity_check"); got != "ok" {
		t.Errorf("integrity check: %s", got)
	}
}

func TestUTF16Database(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "PRAGMA encoding = 'UTF-16le'; CREATE TABLE t(a); INSERT INTO t VALUES('héllo 世界 🎉'), ('')")
	if got := queryText(t, c, "PRAGMA encoding"); got != "UTF-16le" {
		t.Fatalf("encoding %s", got)
	}
	if got := queryText(t, c, "SELECT a FROM t WHERE a != ''"); got != "héllo 世界 🎉" {
		t.Errorf("got %q", got)
	}
}

func TestInterrupt(t *testing.T) {
	c := openTest(t, ":memory:")
	time.AfterFunc(50*time.Millisecond, c.Interrupt)
	start := time.Now()
	err := c.Exec("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT count(*) FROM n")
	var e *Error
	if !errors.As(err, &e) || e.Code != codeInterrupt {
		t.Errorf("an interrupted query: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("interrupting took %v", took)
	}
	if got := queryText(t, c, "SELECT 1"); got != "1" {
		t.Error("the connection does not work after an interrupt")
	}
}

// Connections in parallel see only whole transactions, in each journal mode.
func TestConcurrentConnections(t *testing.T) {
	for _, mode := range []string{"delete", "wal"} {
		t.Run(mode, func(t *testing.T) {
			name := filepath.Join(t.TempDir(), "a.db") + "?_pragma=busy_timeout(60000)&_pragma=synchronous(off)"
			c := openTest(t, name)
			mustExec(t, c, "PRAGMA journal_mode = "+mode)
			mustExec(t, c, "CREATE TABLE t(id INTEGER PRIMARY KEY, n INTEGER)")
			mustExec(t, c, "INSERT INTO t VALUES(1, 500), (2, 500)")
			const each = 100
			var wg sync.WaitGroup
			for g := range 8 {
				wg.Go(func() {
					c, err := Open(name)
					if err != nil {
						t.Error(err)
						return
					}
					defer c.Close()
					for i := range each {
						if g%2 == 0 {
							err = c.Exec("BEGIN IMMEDIATE; UPDATE t SET n = n - 1 WHERE id = 1; UPDATE t SET n = n + 1 WHERE id = 2; COMMIT")
						} else {
							var s *Stmt
							if s, err = c.Prepare("SELECT sum(n) FROM t"); err == nil {
								if _, err = s.Step(); err == nil && s.ColumnInt64(0) != 1000 {
									err = fmt.Errorf("the total is %d, want 1000", s.ColumnInt64(0))
								}
								s.Close()
							}
						}
						if err != nil {
							t.Errorf("goroutine %d, step %d: %v", g, i, err)
							return
						}
					}
				})
			}
			wg.Wait()
			if got := queryText(t, c, "SELECT n FROM t WHERE id = 2"); got != fmt.Sprint(500+4*each) {
				t.Errorf("got %s, want %d: an update was lost", got, 500+4*each)
			}
			if got := queryText(t, c, "PRAGMA integrity_check"); got != "ok" {
				t.Errorf("integrity check: %s", got)
			}
		})
	}
}

const processWrites = 200

func writerProcess(path string) {
	c, err := Open(path + "?_pragma=busy_timeout(60000)&_pragma=synchronous(off)")
	for i := 0; err == nil && i < processWrites; i++ {
		err = c.Exec("BEGIN IMMEDIATE; UPDATE t SET n = n + 1; COMMIT")
	}
	if err == nil {
		err = c.Close()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Processes exclude each other with file locks and, in WAL mode, shared
// memory.
func TestProcesses(t *testing.T) {
	requireSQLite(t)
	for _, mode := range []string{"delete", "wal"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.db")
			c := openTest(t, path)
			mustExec(t, c, "PRAGMA journal_mode = "+mode+"; CREATE TABLE t(n); INSERT INTO t VALUES(0)")
			const processes = 4
			var wg sync.WaitGroup
			for range processes {
				wg.Go(func() {
					cmd := exec.Command(os.Args[0])
					cmd.Env = append(os.Environ(), "ZIGO_SQLITE_WRITER="+path)
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Errorf("%v: %s", err, out)
					}
				})
			}
			wg.Wait()
			if got := queryText(t, c, "SELECT n FROM t"); got != fmt.Sprint(processes*processWrites) {
				t.Errorf("got %s, want %d: an update was lost", got, processes*processWrites)
			}
		})
	}
}

// Reading a column without a row, or one that does not exist, panics
// instead of returning an earlier row's values.
func TestColumnPanics(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, "SELECT 1, 2 UNION ALL SELECT 3, 4")
	panics := func(when string, column int) {
		t.Helper()
		defer func() {
			t.Helper()
			if recover() == nil {
				t.Errorf("reading column %d %s did not panic", column, when)
			}
		}()
		s.ColumnInt64(column)
	}
	step := func(want bool) {
		t.Helper()
		if more, err := s.Step(); more != want || err != nil {
			t.Fatalf("Step: %v, %v; want %v", more, err, want)
		}
	}
	panics("before Step", 0)
	for range 2 {
		for range 2 {
			step(true)
			// The batch has another row's values after this one's.
			panics("after the last one", 2)
			panics("before the first one", -1)
		}
		step(false)
		panics("after the last row", 0)
		s.Reset()
		panics("after Reset", 0)
	}
	step(true)
	if _, err := s.Exec(); err != nil {
		t.Fatal(err)
	}
	panics("after Exec", 0)
	step(true)
	s.Close()
	panics("after Close", 0)
}

// Regression test: after a reused statement, Exec once copied the whole
// query to look for another statement.
func TestExecAllocations(t *testing.T) {
	c := openTest(t, ":memory:")
	for _, query := range []string{"SELECT 1", "SELECT 1; ", "SELECT 1 /*" + strings.Repeat("x", 10000) + "*/"} {
		mustExec(t, c, query)
		if allocs := testing.AllocsPerRun(100, func() { mustExec(t, c, query) }); allocs != 0 {
			t.Errorf("running %.20q again allocates %v times", query, allocs)
		}
	}
}

// The functions that run for every column read must be small enough to
// inline. When they were not, reading columns took 8% longer.
func TestInlining(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	cmd := exec.Command("go", "build", "-gcflags=-m=2", ".")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"cell", "bytes", "ColumnInt64", "ColumnFloat", "ColumnRaw"} {
		if !strings.Contains(string(out), "can inline (*Stmt)."+name+" ") {
			t.Errorf("the compiler cannot inline Stmt.%s", name)
		}
	}
	// Row's other methods inline this, so reading a value is only one call.
	if !strings.Contains(string(out), "can inline Row.value ") {
		t.Error("the compiler cannot inline Row.value")
	}
}
