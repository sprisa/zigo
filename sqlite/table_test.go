package sqlite

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func mustTable(t testing.TB, s *Stmt) *Table {
	t.Helper()
	table, err := s.Table()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(table.Close)
	return table
}

// A table has exactly what Step returns, for every type and size.
func TestTableMatchesStep(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(id INTEGER PRIMARY KEY, a, b, c); BEGIN")
	ins := mustPrepare(t, c, "INSERT INTO t(a, b, c) VALUES(?, ?, ?)")
	rng := rand.New(rand.NewPCG(5, 6))
	const rows = 3000
	for range rows {
		for p := 1; p <= 3; p++ {
			size := rng.IntN(40)
			if rng.IntN(200) == 0 {
				size = rng.IntN(300_000)
			}
			switch rng.IntN(6) {
			case 0:
				ins.BindNull(p)
			case 1:
				ins.BindInt64(p, int64(rng.Uint64()))
			case 2:
				ins.BindFloat(p, rng.NormFloat64()*1e10)
			case 3:
				ins.BindText(p, strings.Repeat("é", size))
			case 4:
				ins.BindBlob(p, bytes.Repeat([]byte{0, byte(size)}, size))
			case 5:
				ins.BindText(p, "")
			}
		}
		if _, err := ins.Exec(); err != nil {
			t.Fatal(err)
		}
	}
	ins.Close()
	mustExec(t, c, "COMMIT")

	for _, where := range []string{"id > ?", "id <= ? + 1", "id < ?"} { // Most rows, one and none.
		s := mustPrepare(t, c, "SELECT * FROM t WHERE "+where+" ORDER BY id")
		s.BindInt64(1, 0)
		table := mustTable(t, s)
		if table.NumColumns() != 4 || table.ColumnName(3) != "c" {
			t.Fatalf("%d columns", table.NumColumns())
		}
		// The statement can be stepped afterwards, with the same parameters.
		n := 0
		for row := range table.All() {
			if more, err := s.Step(); !more || err != nil {
				t.Fatalf("%s: row %d: %v, %v", where, n, more, err)
			}
			for i := range 4 {
				if row.Type(i) != s.ColumnType(i) || row.Int64(i) != s.ColumnInt64(i) || row.Float(i) != s.ColumnFloat(i) ||
					row.Bool(i) != s.ColumnBool(i) || row.Text(i) != s.ColumnText(i) ||
					!bytes.Equal(row.Raw(i), s.ColumnRaw(i)) || (row.Bytes(i) == nil) != (s.ColumnBytes(i) == nil) ||
					!bytes.Equal(row.Bytes(i), s.ColumnBytes(i)) {
					t.Fatalf("%s: row %d, column %d differs: types %d and %d", where, n, i, row.Type(i), s.ColumnType(i))
				}
			}
			n++
		}
		if more, err := s.Step(); more || err != nil || n != table.NumRows() {
			t.Fatalf("%s: after %d of %d rows: %v, %v", where, n, table.NumRows(), more, err)
		}
		s.Close()
	}
}

// A table keeps each block of a column in as few bytes as it needs, without
// changing any values.
func TestTablePacking(t *testing.T) {
	c := openTest(t, ":memory:")
	ints := func(low int64, difference uint64) func(int) any {
		return func(i int) any {
			switch i % 3 {
			case 0:
				return low
			case 1:
				return int64(uint64(low) + difference)
			}
			return int64(uint64(low) + difference/2)
		}
	}
	withNulls := func(f func(int) any) func(int) any {
		return func(i int) any {
			if i%2 == 1 {
				return nil
			}
			return f(i / 2)
		}
	}
	text := func(size int) func(int) any {
		return func(i int) any { return strings.Repeat(string(rune('a'+i%26)), size) }
	}
	for _, column := range []struct {
		name  string
		value func(i int) any
		width uint32 // Of every full block, unless it is anyWidth.
		mixed bool
	}{
		{"same", ints(-5, 0), 0, false},
		{"1 byte", ints(1e15, 1<<8-1), 1, false},
		{"more than 1 byte", ints(-100, 1<<8), 2, false},
		{"2 bytes", ints(-1<<15, 1<<16-1), 2, false},
		{"more than 2 bytes", ints(7, 1<<16), 4, false},
		{"4 bytes", ints(-1<<31, 1<<32-1), 4, false},
		{"more than 4 bytes", ints(0, 1<<32), 8, false},
		{"8 bytes", ints(math.MinInt64, math.MaxUint64), 8, false},
		{"largest", ints(math.MaxInt64-3, 3), 1, false},
		{"smallest", ints(math.MinInt64, 3), 1, false},
		{"null", func(int) any { return nil }, 0, false},
		{"nulls do not need larger differences", withNulls(ints(1e15, 200)), 1, true},
		{"nulls first", func(i int) any { return withNulls(ints(-1e15, 200))(i + 1) }, 1, true},
		{"floats", func(i int) any { return float64(i)*1.1 - 1000 }, 8, false},
		{"special floats", func(i int) any {
			return []float64{math.Inf(1), math.Inf(-1), math.Copysign(0, -1), math.MaxFloat64, math.SmallestNonzeroFloat64}[i%5]
		}, 8, false},
		{"the same float", func(int) any { return 0.1 }, 0, false},
		{"numbers", func(i int) any {
			if i%3 == 0 {
				return float64(i) + 0.5
			}
			return int64(-i)
		}, 8, true},
		{"one different type", func(i int) any {
			if i%tableBlockRows == tableBlockRows-1 {
				return "last"
			}
			return int64(i % 2)
		}, anyWidth, true},
		{"empty strings", text(0), 2, false},
		{"short strings", text(20), 2, false},
		{"254 bytes", text(254), 4, false},
		{"255 bytes", text(255), 4, false},
		{"256 bytes", text(256), 4, false},
		{"70000 bytes", func(i int) any { return text(i % 64 / 63 * 70000)(i) }, 4, false},
		{"everything", func(i int) any {
			return []any{nil, int64(i), 1.5 * float64(i), text(i % 300)(i), []byte{0, byte(i)}, []byte{}}[i%6]
		}, anyWidth, true},
	} {
		t.Run(column.name, func(t *testing.T) {
			mustExec(t, c, "DROP TABLE IF EXISTS p; CREATE TABLE p(id INTEGER PRIMARY KEY, v); BEGIN")
			insert := mustPrepare(t, c, "INSERT INTO p VALUES(?, ?)")
			for i := range 2*tableBlockRows + 5 {
				insert.BindInt64(1, int64(i))
				if err := insert.bindValue(2, column.value(i)); err != nil {
					t.Fatal(err)
				}
				if _, err := insert.Exec(); err != nil {
					t.Fatal(err)
				}
			}
			insert.Close()
			mustExec(t, c, "COMMIT")
			// The value alone, so that its last difference is the table's
			// last, and between other columns. Regression test: with fewer than
			// 5, columns that move in the wrong order do not overwrite others.
			for _, columns := range []string{"v", "id, v, -id", "id, v, -id, id*3, v, id%7, -id, v, id/2"} {
				at := strings.Index(columns, "v") / len("id, ")
				s := mustPrepare(t, c, "SELECT "+columns+" FROM p ORDER BY id LIMIT ?")
				for _, n := range []int{1, 2, 15, 16, 17, 64, 65, 256, 257, tableBlockRows - 1, tableBlockRows,
					tableBlockRows + 1, 2*tableBlockRows - 1, 2 * tableBlockRows, 2*tableBlockRows + 5} {
					s.BindInt64(1, int64(n))
					table := mustTable(t, s)
					if table.NumRows() != n {
						t.Fatalf("%d rows, want %d", table.NumRows(), n)
					}
					for r, row := 0, (Row{}); r < n; r++ {
						if more, err := s.Step(); !more || err != nil {
							t.Fatal(more, err)
						}
						row = table.Row(r)
						for i := range table.NumColumns() {
							if row.Type(i) != s.ColumnType(i) || row.Int64(i) != s.ColumnInt64(i) ||
								math.Float64bits(row.Float(i)) != math.Float64bits(s.ColumnFloat(i)) ||
								!bytes.Equal(row.Raw(i), s.ColumnRaw(i)) || row.Text(i) != s.ColumnText(i) {
								t.Fatalf("SELECT %s: row %d of %d, column %d: %q with type %d, want %q with type %d",
									columns, r, n, i, row.Text(i), row.Type(i), s.ColumnText(i), s.ColumnType(i))
							}
						}
					}
					for block := range n / tableBlockRows {
						got := table.columns[block*table.NumColumns()+at]
						if column.width != anyWidth && got.width != column.width {
							t.Errorf("block %d of %d rows has %d-byte differences, want %d", block, n, got.width, column.width)
						}
						if (got.typeMask != 0) != column.mixed {
							t.Errorf("block %d of %d rows has a type for each value: %v, want %v", block, n, got.typeMask != 0, column.mixed)
						}
					}
					table.Close()
				}
				s.Close()
			}
		})
	}
}

const anyWidth = 255

// Rows like many applications' take about half the memory they would with 8
// bytes for each value, and a byte for its type.
func TestTableSize(t *testing.T) {
	c := openTest(t, ":memory:")
	const rows = 100 * tableBlockRows
	s := mustPrepare(t, c, fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d)
		SELECT i, 1700000000000 + i*60000, printf('user%%08d@example.com', i), i %% 2 FROM n`, rows))
	defer s.Close()
	table := mustTable(t, s)
	// The string is 24 bytes, and its length 1. The differences are 2, 4, 2
	// and 1. A block's descriptions and types take 192 bytes.
	block := int(uintptr(table.columns[4].data) - uintptr(table.columns[0].data))
	if got := float64(rows/tableBlockRows*(block+4*int(unsafe.Sizeof(tableColumn{})))+len(table.text)) / rows; got > 34.2 {
		t.Errorf("the table takes %.2f bytes for each row, want at most 34.2", got)
	}
}

// A table outlives its statement and connection.
func TestTableOutlivesConn(t *testing.T) {
	requireSQLite(t)
	c, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	s := mustPrepare(t, c, "SELECT 'text', x'0102', 7")
	table := mustTable(t, s)
	s.Close()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	if r := table.Row(0); r.Text(0) != "text" || string(r.Bytes(1)) != "\x01\x02" || r.Int64(2) != 7 {
		t.Error("the table changed when its connection closed")
	}
	if _, err := s.Table(); !errors.Is(err, ErrClosed) {
		t.Errorf("a closed statement's table: %v", err)
	}
}

func TestTableEdges(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a); INSERT INTO t VALUES(1)")
	query := mustPrepare(t, c, "SELECT * FROM t")
	if table := mustTable(t, query); table.NumColumns() != 1 {
		t.Errorf("%d columns", table.NumColumns())
	}
	// While the statement is running, which it ends.
	if more, err := query.Step(); !more || err != nil {
		t.Fatal(more, err)
	}
	mustExec(t, c, "ALTER TABLE t ADD COLUMN b DEFAULT 'x'")
	table := mustTable(t, query)
	if table.NumColumns() != 2 || table.ColumnName(1) != "b" || table.Row(0).Text(1) != "x" {
		t.Errorf("after the schema changed: %d columns", table.NumColumns())
	}
	if more, err := query.Step(); !more || err != nil || query.ColumnText(1) != "x" || query.ColumnName(1) != "b" {
		t.Errorf("stepping after the schema changed: %v, %v", more, err)
	}
	query.Close()

	// A statement without rows still runs.
	update := mustPrepare(t, c, "UPDATE t SET a = ?")
	update.BindText(1, "new")
	if table := mustTable(t, update); table.NumRows() != 0 || table.NumColumns() != 0 {
		t.Errorf("an update has %d rows", table.NumRows())
	}
	update.BindText(2, "no such parameter")
	if _, err := update.Table(); err == nil {
		t.Error("a bad parameter succeeded")
	}
	update.Close()
	if got := queryText(t, c, "SELECT a FROM t"); got != "new" {
		t.Errorf("the update set %q", got)
	}
}

// Using a closed table, or a row or column that does not exist, panics
// instead of reading memory that was freed or is another value's.
func TestTablePanics(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, "SELECT 1, 'text' UNION ALL SELECT 2, 'more'")
	defer s.Close()
	table, err := s.Table()
	if err != nil {
		t.Fatal(err)
	}
	panics := func(what string, f func()) {
		t.Helper()
		defer func() {
			t.Helper()
			if recover() == nil {
				t.Errorf("%s did not panic", what)
			}
		}()
		f()
	}
	row := table.Row(0)
	for _, i := range []int{-1, 2} {
		panics("a bad row", func() { table.Row(i) })
		for name, f := range map[string]func(int){
			"Type":  func(i int) { row.Type(i) },
			"Int64": func(i int) { row.Int64(i) },
			"Float": func(i int) { row.Float(i) },
			"Bool":  func(i int) { row.Bool(i) },
			"Text":  func(i int) { row.Text(i) },
			"Bytes": func(i int) { row.Bytes(i) },
			"Raw":   func(i int) { row.Raw(i) },
		} {
			// Column 2 of row 0 would be column 0 of row 1.
			panics(name+" of a bad column", func() { f(i) })
		}
	}
	if table.Size() <= 0 {
		t.Errorf("its size is %d", table.Size())
	}
	table.Close()
	table.Close()
	if table.NumRows() != 0 || table.Size() != 0 {
		t.Error("a closed table still has rows")
	}
	panics("Table.Row after Close", func() { table.Row(0) })
	panics("Row.Int64 after Close", func() { row.Int64(0) })
	panics("Row.Text after Close", func() { row.Text(1) })
	panics("Row.Type after Close", func() { row.Type(1) })
	for range table.All() {
		t.Error("a closed table has a row")
	}
}

func TestCollect(t *testing.T) {
	c := openTest(t, ":memory:")
	type user struct {
		id   int64
		name string
	}
	s := mustPrepare(t, c, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 10000) SELECT i, 'user' || i FROM n WHERE i <= ?")
	defer s.Close()
	for _, n := range []int{0, 1, 10_000} {
		s.BindInt64(1, int64(n))
		users, err := Collect(s, func(r *Row) user { return user{r.Int64(0), r.Text(1)} })
		if err != nil || len(users) != n || cap(users) != n {
			t.Fatalf("%d users with room for %d, %v; want %d", len(users), cap(users), err, n)
		}
		runtime.GC() // The table's memory is gone, but not the strings.
		for i, u := range users {
			if u != (user{int64(i + 1), "user" + strconv.Itoa(i+1)}) {
				t.Fatalf("user %d is %+v", i, u)
			}
		}
	}
	// A panic in convert frees the table, and leaves the statement usable.
	func() {
		defer func() {
			if recover() != "stop" {
				t.Error("the panic did not reach Collect's caller")
			}
		}()
		Collect(s, func(*Row) int { panic("stop") })
	}()
	if got, err := Collect(s, func(r *Row) int64 { return r.Int64(0) }); err != nil || len(got) != 10_000 {
		t.Errorf("after a panic: %d rows, %v", len(got), err)
	}
}

// residentMB returns how much of the process is in memory, after collecting
// garbage and waiting for cleanups.
func residentMB(t *testing.T) int {
	t.Helper()
	for range 3 {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		t.Skip(err)
	}
	pages, err := strconv.Atoi(strings.Fields(string(data))[1])
	if err != nil {
		t.Fatal(err)
	}
	return pages * os.Getpagesize() >> 20
}

// Queries that fail part way, closed tables, and tables that were never
// closed all free their memory.
func TestTableMemory(t *testing.T) {
	c := openTest(t, ":memory:")
	// 4 MB of text, and an error after the last row if ?1 is 1.
	s := mustPrepare(t, c, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 4001)
		SELECT i, CASE WHEN i <= 4000 THEN printf('%01000d', i) WHEN ?1 THEN abs(-9223372036854775807 - 1) END FROM n`)
	defer s.Close()
	for _, c := range []struct {
		name string
		fail bool
		use  func(*Table)
	}{
		{"error", true, nil},
		{"closed", false, (*Table).Close},
		{"not closed", false, func(*Table) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s.BindBool(1, c.fail)
			run := func(n int) {
				for i := range n {
					table, err := s.Table()
					if (err != nil) != c.fail {
						t.Fatal(err)
					}
					if c.fail {
						var e *Error
						if !errors.As(err, &e) || !strings.Contains(e.Message, "integer overflow") {
							t.Fatal(err)
						}
						continue
					}
					if table.NumRows() != 4001 || table.Row(3999).Int64(1) != 0 || !strings.HasSuffix(table.Row(3999).Text(1), "04000") {
						t.Fatal("the table is wrong")
					}
					c.use(table)
					if i%10 == 9 {
						// Tables hardly affect when the collector runs.
						runtime.GC()
					}
				}
			}
			run(40)
			before := residentMB(t)
			run(200) // 800 MB of text.
			after := residentMB(t)
			t.Logf("%d MB before, %d MB after", before, after)
			if after > before+150 {
				t.Errorf("memory use grew from %d to %d MB", before, after)
			}
		})
	}
}

// The collector must not free a table while one of its methods is still
// reading it, even when nothing else refers to the table.
func TestTableKeptAlive(t *testing.T) {
	requireSQLite(t)
	var stop atomic.Bool
	var load sync.WaitGroup
	for range 2 {
		load.Go(func() {
			for !stop.Load() {
				runtime.GC()
			}
		})
	}
	// Tables come faster than a slow machine's collector frees them, so
	// limit how many wait for it, or they could use all of its memory.
	const maxWaiting = 32
	var waiting atomic.Int64
	// Without keeping tables alive, each try has a small chance of failing,
	// so there are many.
	duration := 3 * time.Second
	if testing.Short() {
		duration = 200 * time.Millisecond
	}
	deadline := time.Now().Add(duration)
	var tries atomic.Int64
	var work sync.WaitGroup
	for g := range 16 {
		work.Go(func() {
			c, err := Open(":memory:")
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			s := mustPrepare(t, c, "SELECT ?")
			defer s.Close()
			// Over the size of block that malloc keeps for reuse, so reading
			// it after it is freed crashes.
			want := strings.Repeat(string(rune('a'+g)), 9<<20)
			s.BindText(1, want)
			for i := 0; time.Now().Before(deadline); i++ {
				if waiting.Add(1) > maxWaiting {
					waiting.Add(-1)
					time.Sleep(100 * time.Microsecond)
					continue
				}
				table, err := s.Table()
				if err != nil {
					t.Error(err)
					return
				}
				tries.Add(1)
				// This does not keep the table alive.
				runtime.AddCleanup(table, func(int) { waiting.Add(-1) }, 0)
				row := table.Row(0) // The last use of table.
				var same bool
				if i%2 == 0 {
					same = row.Text(0) == want
				} else {
					same = string(row.Bytes(0)) == want
				}
				if !same {
					t.Errorf("goroutine %d: the text is wrong", g)
					return
				}
			}
		})
	}
	work.Wait()
	stop.Store(true)
	load.Wait()
	t.Logf("%d tries", tries.Load())
}

func TestTableConcurrentReads(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20000) SELECT i, 'row ' || i FROM n")
	defer s.Close()
	table := mustTable(t, s)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			i := 0
			for row := range table.All() {
				i++
				if row.Int64(0) != int64(i) || row.Text(1) != fmt.Sprint("row ", i) {
					t.Errorf("row %d is %d, %q", i, row.Int64(0), row.Text(1))
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestTableInterrupt(t *testing.T) {
	c := openTest(t, ":memory:")
	s := mustPrepare(t, c, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT i FROM n WHERE i % 1000 = 0")
	defer s.Close()
	time.AfterFunc(50*time.Millisecond, c.Interrupt)
	_, err := s.Table()
	var e *Error
	if !errors.As(err, &e) || e.Code != codeInterrupt {
		t.Errorf("an interrupted table: %v", err)
	}
}
