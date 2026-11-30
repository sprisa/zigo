package sqlite

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"unsafe"

	"github.com/sprisa/zigo/sqlite/lib"
)

// zigo_read reads most values from SQLite's own memory, so it must agree with
// SQLite's functions for every kind of value, in Step and in Table.
func TestReadsSameAsSQLite(t *testing.T) {
	requireSQLite(t)
	const setup = `
		CREATE TABLE t(i INTEGER, r REAL, s TEXT, b BLOB, n NUMERIC, any, g REAL AS (i) VIRTUAL, gs REAL AS (i) STORED);
		CREATE INDEX ti ON t(g, gs, s);
		CREATE TABLE strict(i INTEGER, r REAL, s TEXT, b BLOB, a ANY) STRICT;
		INSERT INTO t(i, r, s, b, n, any) VALUES
			(1, 2, 'text', x'0001ff', '3.0', 'x'),
			(-9223372036854775808, 1e300, '', x'', 9223372036854775807, NULL),
			(NULL, NULL, NULL, NULL, NULL, NULL),
			('not a number', 'nor this', 5, 'text', '1e3', 1.5),
			(1.5, 9007199254740993, 2.5, 7, 'abc', zeroblob(10)),
			(0, -0.0, 'é漢字👍🏽', zeroblob(100), x'6162', x''),
			(5, 1e999, char(0, 97, 0), CAST('a' AS BLOB), -1e999, 4294967296);
		INSERT INTO strict VALUES(1, 2, 'a', x'01', 3), (NULL, 4.5, '', x'', 'any');
		CREATE VIRTUAL TABLE f USING fts5(a, b);
		INSERT INTO f VALUES('one two', 'three'), ('two', 'four');`
	long := strings.Repeat("long", 20_000)
	queries := []string{
		"SELECT * FROM t",
		"SELECT * FROM t ORDER BY s, rowid DESC",
		"SELECT g, gs, s FROM t INDEXED BY ti WHERE g IS NOT NULL ORDER BY g",
		"SELECT DISTINCT r, n, g FROM t",
		"SELECT * FROM strict",
		"SELECT i+1, r*2, s||'x', b||b, n, coalesce(any, 'none') FROM t",
		"SELECT sum(i), avg(r), total(r), group_concat(s), max(b), min(any), count(*) FROM t",
		"SELECT sum(r) OVER (ORDER BY rowid), lag(s) OVER (ORDER BY rowid), first_value(b) OVER (ORDER BY rowid) FROM t",
		// Constants are in the same memory for every row.
		"SELECT 1, 2.5, 'constant', x'0102', NULL, zeroblob(5), '', x'', i FROM t",
		"SELECT ?1, ?2, ?3, ?4, ?5, i FROM t",
		"SELECT ?1 UNION ALL SELECT ?2 UNION ALL SELECT ?3 UNION ALL SELECT ?4 UNION ALL SELECT ?5",
		"SELECT json('[1,2]'), json_extract('{\"a\":1.0}', '$.a'), json_array(1, 2), jsonb('[1]'), json_quote('x')",
		"SELECT j.* FROM json_each('[1, 2.5, \"a\", null, true, [3]]') j",
		"SELECT CAST(i AS TEXT), CAST(s AS BLOB), CAST(b AS TEXT), CAST(s AS REAL), CAST(r AS INTEGER) FROM t",
		"SELECT x'', hex(b), quote(any), typeof(r), unhex('4142'), substr(b, 2), substr(s, 2, 1), replace(s, 't', 'TT') FROM t",
		// SQLite has not expanded these, unlike constant ones.
		"SELECT zeroblob(i) FROM (SELECT 5 AS i UNION ALL SELECT 0 UNION ALL SELECT 70000)",
		"SELECT zeroblob(0), zeroblob(3)||x'01', CAST(zeroblob(4) AS TEXT), substr(zeroblob(9), 3)",
		"SELECT rank, highlight(f, 0, '[', ']'), a, f.* FROM f WHERE f MATCH 'two' ORDER BY rank",
		"SELECT i IS NULL, i = 1, i BETWEEN 0 AND 5, r IN (2, 3), iif(i, s, b) FROM t",
		"WITH RECURSIVE n(i, s) AS (SELECT 1, 'a' UNION ALL SELECT i+1, s||i FROM n WHERE i < 200) SELECT i, s, i*1.5, CAST(s AS BLOB) FROM n",
		"PRAGMA table_xinfo(t)",
		"EXPLAIN QUERY PLAN SELECT * FROM t WHERE i = 1",
		"INSERT INTO strict VALUES(9, 9, 'nine', x'09', 9.0) RETURNING *, r, a",
		"DELETE FROM strict WHERE i = 9 RETURNING r, a, s",
		// Too large for a batch, and then for its buffer.
		"SELECT ?3, i, ?6, s FROM t", "SELECT ?6 || i, s, b FROM t",
	}
	for _, encoding := range []string{"UTF-8", "UTF-16le", "UTF-16be"} {
		c := openTest(t, ":memory:")
		mustExec(t, c, "PRAGMA encoding = '"+encoding+"';"+setup)
		for _, query := range queries {
			s, err := c.Prepare(query)
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			for i, n := 1, len(s.params); i <= n; i++ {
				switch i {
				case 1:
					s.BindInt64(i, math.MinInt64)
				case 2:
					s.BindFloat(i, -2)
				case 3:
					s.BindText(i, "bound é")
				case 4:
					s.BindBlob(i, []byte{0, 1})
				case 6:
					s.BindText(i, long)
				}
			}
			run := func(read func() []string) []string {
				t.Helper()
				// So that statements that make changes return the same.
				mustExec(t, c, "SAVEPOINT a")
				defer mustExec(t, c, "ROLLBACK TO a; RELEASE a")
				return read()
			}
			if strings.HasPrefix(query, "DELETE") {
				mustExec(t, c, "INSERT INTO strict VALUES(9, 9, 'nine', x'09', 9.0)")
			}
			want := run(func() []string { return readWithSQLite(t, c, s) })
			stepped := run(func() (rows []string) {
				for {
					more, err := s.Step()
					if err != nil {
						t.Fatalf("%s: %v", query, err)
					}
					if !more {
						s.Reset()
						return rows
					}
					var row strings.Builder
					for i := range s.columns {
						v := s.cell(i)
						if v.typ == Text || v.typ == Blob {
							fmt.Fprintf(&row, "%d:%q ", v.typ, s.ColumnRaw(i))
						} else {
							fmt.Fprintf(&row, "%d:%x ", v.typ, number(v.typ, v.v))
						}
					}
					rows = append(rows, row.String())
				}
			})
			table := run(func() (rows []string) {
				tb, err := s.Table()
				if err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				defer tb.Close()
				for r := range tb.All() {
					var row strings.Builder
					for i := range tb.NumColumns() {
						v, typ := r.value(i)
						if typ == Text || typ == Blob {
							fmt.Fprintf(&row, "%d:%q ", typ, r.Raw(i))
						} else {
							fmt.Fprintf(&row, "%d:%x ", typ, number(typ, v))
						}
					}
					rows = append(rows, row.String())
				}
				return rows
			})
			if len(want) == 0 {
				t.Errorf("%s: %s has no rows", encoding, query)
			}
			for name, got := range map[string][]string{"Step": stepped, "Table": table} {
				if len(got) != len(want) {
					t.Errorf("%s: %s\n%s has %d rows, want %d", encoding, query, name, len(got), len(want))
					continue
				}
				for i := range got {
					if got[i] != want[i] {
						t.Errorf("%s: %s\n%s's row %d is %.300s\nSQLite's is %.300s", encoding, query, name, i, got[i], want[i])
						break
					}
				}
			}
			s.Close()
		}
	}
}

// Rows that do not fit in what is left of a batch's buffer, whichever of
// their columns is the first that does not.
func TestRowsThatDoNotFit(t *testing.T) {
	c := openTest(t, ":memory:")
	rng := rand.New(rand.NewPCG(9, 10))
	sizes := []int{0, 1, 100, 500, 1000, 1023, 1024, 1025, 4095, 4096, 4097, 16 << 10, 64<<10 - 1, 64 << 10, 64<<10 + 1, 100_000}
	for _, encoding := range []string{"UTF-8", "UTF-16le"} {
		if encoding != "UTF-8" {
			c = openTest(t, ":memory:")
		}
		mustExec(t, c, "PRAGMA encoding = '"+encoding+"'; CREATE TABLE t(a, b, c, d)")
		var want []string
		insert := mustPrepare(t, c, "INSERT INTO t VALUES(?, ?, ?, ?)")
		for i := range 2000 {
			var row [4]string
			for j := range row {
				n := rng.IntN(60)
				if rng.IntN(12) == 0 {
					n = sizes[rng.IntN(len(sizes))]
				}
				row[j] = strings.Repeat(string(rune('a'+(i+j)%26)), n)
				if j%2 == 0 {
					insert.BindText(j+1, row[j])
				} else {
					insert.BindBlob(j+1, []byte(row[j]))
				}
			}
			if _, err := insert.Exec(); err != nil {
				t.Fatal(err)
			}
			want = append(want, strings.Join(row[:], "|"))
		}
		insert.Close()
		// Twice, since the buffer keeps its size.
		s := mustPrepare(t, c, "SELECT a, b, zeroblob(length(a) % 3), c, d, 7 FROM t ORDER BY rowid")
		for range 2 {
			for i, w := range want {
				if more, err := s.Step(); !more || err != nil {
					t.Fatalf("%s: row %d: %v, %v", encoding, i, more, err)
				}
				got := strings.Join([]string{s.ColumnText(0), s.ColumnText(1), s.ColumnText(3), s.ColumnText(4)}, "|")
				zeros := len(s.ColumnText(0)) % 3
				if got != w || string(s.ColumnRaw(2)) != strings.Repeat("\x00", zeros) || s.ColumnInt64(5) != 7 {
					t.Fatalf("%s: row %d, of %d bytes, is wrong", encoding, i, len(w))
				}
			}
			if more, err := s.Step(); more || err != nil {
				t.Fatalf("%s: after the last row: %v, %v", encoding, more, err)
			}
			s.Reset()
		}
		s.Close()
	}
}

// number returns an integer, or a float's bits. A null has neither.
func number(typ Type, v int64) int64 {
	if typ == Null {
		return 0
	}
	return v
}

// readWithSQLite reads all of a statement's rows with only SQLite's own
// functions.
func readWithSQLite(t *testing.T, c *Conn, s *Stmt) (rows []string) {
	t.Helper()
	for i, p := range s.params {
		n, ok := int32(i+1), int32(0)
		switch p.typ {
		case Integer:
			ok = lib.BindInt64(s.stmt, n, p.v)
		case Float:
			ok = lib.BindDouble(s.stmt, n, math.Float64frombits(uint64(p.v)))
		case Text:
			ok = lib.BindText(s.stmt, n, s.refs[i], p.n, nil)
		case Blob:
			ok = lib.BindBlob(s.stmt, n, s.refs[i], p.n, nil)
		}
		if ok != 0 {
			t.Fatal(c.error(ok))
		}
	}
	defer lib.ClearBindings(s.stmt)
	defer lib.Reset(s.stmt)
	for {
		rc := lib.Step(s.stmt)
		if rc == codeDone {
			return rows
		}
		if rc != codeRow {
			t.Fatal(c.error(rc))
		}
		var row strings.Builder
		for i := range lib.ColumnCount(s.stmt) {
			switch typ := Type(lib.ColumnType(s.stmt, i)); typ {
			case Text:
				p := lib.ColumnText(s.stmt, i)
				fmt.Fprintf(&row, "%d:%q ", typ, copyBytes(p, lib.ColumnBytes(s.stmt, i)))
			case Blob:
				p := lib.ColumnBlob(s.stmt, i)
				fmt.Fprintf(&row, "%d:%q ", typ, copyBytes(p, lib.ColumnBytes(s.stmt, i)))
			case Float:
				fmt.Fprintf(&row, "%d:%x ", typ, int64(math.Float64bits(lib.ColumnDouble(s.stmt, i))))
			case Integer:
				fmt.Fprintf(&row, "%d:%x ", typ, lib.ColumnInt64(s.stmt, i))
			default:
				fmt.Fprintf(&row, "%d:%x ", typ, 0)
			}
		}
		rows = append(rows, row.String())
	}
}

func copyBytes(p uintptr, n int32) []byte {
	if n == 0 {
		return []byte{}
	}
	return append([]byte{}, unsafe.Slice((*byte)(pointer(p)), int(n))...)
}
