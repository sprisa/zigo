package sqlite

import (
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
)

// Strings that share memory must not change when there are more of them,
// whatever their lengths.
func TestStringBlock(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	lengths := []int{0, 1, 63, 64, 65, 127, 128, maxSharedString - 1, maxSharedString, maxSharedString + 1, 5000}
	var b stringBlock
	var got, want []string
	buf := make([]byte, 5000)
	for i := range 20_000 {
		n := rng.IntN(40)
		if rng.IntN(5) == 0 {
			n = lengths[rng.IntN(len(lengths))]
		}
		p := buf[:n]
		for j := range p {
			p[j] = byte(i + j)
		}
		want = append(want, string(p))
		got = append(got, b.string(p))
		clear(p)
		if b.size > maxStringBlock {
			t.Fatalf("a block has %d bytes", b.size)
		}
	}
	runtime.GC()
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("string %d, of %d bytes, is wrong", i, len(want[i]))
		}
	}
}

func TestCollectStrings(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a, b)")
	s := mustPrepare(t, c, "INSERT INTO t VALUES(?, ?)")
	var want []string
	for i := range 3000 {
		text := strings.Repeat(string(rune('a'+i%26)), i%300)
		s.BindText(1, text)
		s.BindBlob(2, []byte(fmt.Sprint("blob", i)))
		if _, err := s.Exec(); err != nil {
			t.Fatal(err)
		}
		want = append(want, fmt.Sprintf("%sblob%d%d", text, i, i+1))
	}
	s.Close()

	q := mustPrepare(t, c, "SELECT a, b, rowid FROM t ORDER BY rowid")
	defer q.Close()
	type row struct{ a, b, id string }
	for range 2 {
		rows, err := Collect(q, func(r *Row) row { return row{r.Text(0), r.Text(1), r.Text(2)} })
		if err != nil || len(rows) != len(want) {
			t.Fatal(len(rows), err)
		}
		runtime.GC()
		for i, r := range rows {
			if r.a+r.b+r.id != want[i] {
				t.Fatalf("row %d is %q, want %q", i, r.a+r.b+r.id, want[i])
			}
		}
	}

	// Tables can be read by several goroutines at once, so their strings
	// are always separate.
	table, err := q.Table()
	if err != nil {
		t.Fatal(err)
	}
	defer table.Close()
	if table.strings != nil {
		t.Error("a Table shares its strings' memory")
	}
}

func TestCollectAllocations(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(a); INSERT INTO t VALUES('a short string')")
	q := mustPrepare(t, c, "SELECT a FROM t")
	defer q.Close()
	collect := func() []string {
		rows, err := Collect(q, func(r *Row) string { return r.Text(0) })
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	one := testing.AllocsPerRun(20, func() { collect() })
	mustExec(t, c, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 9999)
		INSERT INTO t SELECT 'a short string' FROM n`)
	if all := testing.AllocsPerRun(5, func() { collect() }); all > one+100 {
		t.Errorf("collecting 10,000 short strings took %v allocations, and one took %v", all, one)
	}
}

func BenchmarkCollect(b *testing.B) {
	requireSQLite(b)
	c, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	for _, n := range []int{1, 100, 1_000_000} {
		if err := c.Exec(fmt.Sprintf(`DROP TABLE IF EXISTS t; CREATE TABLE t(id INTEGER PRIMARY KEY, created, email, active);
			WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d)
			INSERT INTO t SELECT i, i*1000, 'user'||i||'@example.com', 1 FROM n`, n)); err != nil {
			b.Fatal(err)
		}
		s, err := c.Prepare("SELECT id, created, email, active FROM t")
		if err != nil {
			b.Fatal(err)
		}
		type user struct {
			id, created int64
			email       string
			active      bool
		}
		b.Run(fmt.Sprintf("%d rows", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				users, err := Collect(s, func(r *Row) user { return user{r.Int64(0), r.Int64(1), r.Text(2), r.Bool(3)} })
				if err != nil || len(users) != n {
					b.Fatal(len(users), err)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(n), "ns/row")
		})
		s.Close()
	}
}
