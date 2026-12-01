package streams

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

func requireZig(t testing.TB) {
	t.Helper()
	if !Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

// Must match Counter in streams.zig.
type counter struct {
	last, n, calls, panicAt, failAt, sleep uint64
}

// Must match Texts.
type texts struct {
	sizes  *uint32
	len    uint64
	buf    *byte
	i      uint64
	failAt uint64
}

// Must match Sum.
type sum struct {
	total                 int64
	rows, failAt, panicAt uint64
}

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		if got := fmt.Sprint(recover()); !strings.Contains(got, want) {
			t.Errorf("recovered %q, want it to contain %q", got, want)
		}
	}()
	f()
}

func TestParseLog(t *testing.T) {
	requireZig(t)
	var log strings.Builder
	var want []Entry
	for i := range 1000 {
		e := Entry{Level: []uint8{1, 2, 5}[i%3], Line: uint32(i + 1), Seconds: float64(i) / 4,
			Source: fmt.Sprintf("source%d", i%10), Message: strings.Repeat("é", i%50) + "!"}
		e.Urgent = e.Level >= 2
		want = append(want, e)
		fmt.Fprintf(&log, "%d %v %s: %s\n", e.Level, e.Seconds, e.Source, e.Message)
	}
	entries := ParseLog(log.String())
	for range 2 {
		var got []Entry
		for e, err := range entries {
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, e)
		}
		runtime.GC()
		if !slices.Equal(got, want) {
			t.Fatalf("got %d entries, which are not the same as the %d expected", len(got), len(want))
		}
	}

	var all, some Totals
	if n, err := all.Add(slices.Values(want)); n != len(want) || err != nil {
		t.Fatal(n, err)
	}
	if all.Entries != 1000 || all.Urgent != 666 || all.Seconds != 999*1000/2/4. {
		t.Errorf("unexpected totals: %+v", all)
	}
	for _, e := range want {
		if n, err := some.Add(slices.Values([]Entry{e})); n != 1 || err != nil {
			t.Fatal(n, err)
		}
	}
	if all != some {
		t.Errorf("adding entries one at a time gives %+v, not %+v", some, all)
	}
	want[70].Message = ""
	if n, err := new(Totals).Add(slices.Values(want)); n != 70 || !errors.Is(err, Error("EmptyMessage")) {
		t.Errorf("adding an entry with no message: %d, %v", n, err)
	}
}

func TestParseLogErrors(t *testing.T) {
	requireZig(t)
	for _, c := range []struct {
		line string
		want Error
	}{
		{"x 1 a: b", "InvalidCharacter"},
		{"1", "MissingTime"},
		{"1 2", "MissingSource"},
		{"3 2 a: b", "UnknownLevel"},
		{"256 2 a: b", "Overflow"},
	} {
		for _, before := range []int{0, 1, 2, 5, 30, 100} {
			n := 0
			var errs []error
			for e, err := range ParseLog(strings.Repeat("1 2 a: b\n", before) + c.line + "\n1 2 a: b\n") {
				if err == nil {
					n++
					if len(errs) > 0 {
						t.Errorf("%q: a row after the error", c.line)
					}
					continue
				}
				if e != (Entry{}) {
					t.Errorf("%q: the error comes with %+v", c.line, e)
				}
				errs = append(errs, err)
			}
			if n != before || len(errs) != 1 || !errors.Is(errs[0], c.want) || errs[0].Error() != string(c.want) {
				t.Errorf("%q after %d rows: %d rows, then %v", c.line, before, n, errs)
			}
		}
	}
}

func checkRow(t *testing.T, r CounterRow, n uint64) {
	t.Helper()
	if want := (CounterRow{Odd: n%2 == 1, N: n, Half: float32(n) / 2, Small: -int16(n % 1000)}); r != want {
		t.Fatalf("got %+v, want %+v", r, want)
	}
}

// Regression test: in the prototype, a batch that was full, or had the last
// rows, did not remember the end, so Go asked for more. An iterator can then
// start again, as this one does.
func TestEnd(t *testing.T) {
	requireZig(t)
	for last := range uint64(300) {
		c := &counter{last: last}
		rows := Count(unsafe.Pointer(c))
		var n uint64
		for r := range rows {
			n++
			checkRow(t, r, n)
		}
		for r := range rows {
			t.Fatalf("after the end, got %+v", r)
		}
		if n != last || c.calls != last+1 {
			t.Fatalf("got %d rows from %d calls, want %d from %d", n, c.calls, last, last+1)
		}
	}
}

func TestStopAndContinue(t *testing.T) {
	requireZig(t)
	const last = 200
	for stop := uint64(1); stop <= last; stop++ {
		rows := Count(unsafe.Pointer(&counter{last: last}))
		var n uint64
		for loops := 0; n < last; loops++ {
			if loops > last {
				t.Fatalf("stopping every %d rows: the rows do not end", stop)
			}
			start := n
			for r := range rows {
				n++
				checkRow(t, r, n)
				if n-start == stop {
					break
				}
			}
		}
		for range rows {
			t.Fatal("too many rows")
		}
	}
	// A loop inside another.
	rows := Count(unsafe.Pointer(&counter{last: last}))
	var n uint64
	for r := range rows {
		n++
		checkRow(t, r, n)
		for r := range rows {
			n++
			checkRow(t, r, n)
			if n%7 == 0 {
				break
			}
		}
	}
	if n != last {
		t.Errorf("nested loops got %d rows", n)
	}
	// And iter.Pull.
	next, stop := iter.Pull(Count(unsafe.Pointer(&counter{last: last})))
	defer stop()
	for n := range uint64(last) {
		r, ok := next()
		if !ok {
			t.Fatal("Pull ended early")
		}
		checkRow(t, r, n+1)
	}
	if _, ok := next(); ok {
		t.Error("Pull did not end")
	}
}

func TestReadAhead(t *testing.T) {
	requireZig(t)
	c := &counter{last: 1000}
	var n, most uint64
	for range Count(unsafe.Pointer(c)) {
		n++
		if n == 1 && c.calls != 1 {
			t.Errorf("read %d rows before the first", c.calls)
		}
		most = max(most, c.calls-n)
	}
	if most >= 64 {
		t.Errorf("read %d rows ahead", most)
	}

	c, n = &counter{last: 200}, 0
	for r := range CountSingly(unsafe.Pointer(c)) {
		n++
		checkRow(t, r, n)
		if c.calls != n {
			t.Fatalf("with max_rows = 1, row %d came after %d calls", n, c.calls)
		}
	}
	if n != 200 {
		t.Errorf("got %d rows", n)
	}
}

func TestSlowRows(t *testing.T) {
	requireZig(t)
	c := &counter{last: 30, sleep: 1000}
	var n uint64
	for range Count(unsafe.Pointer(c)) {
		n++
		// The second batch, of up to 4, shows that they are slow.
		if ahead := c.calls - n; ahead > 3 || n >= 5 && ahead > 0 {
			t.Fatalf("at slow row %d, %d rows are read ahead", n, ahead)
		}
	}
	if n != c.last {
		t.Errorf("got %d rows", n)
	}
}

// Rows with text from 0 to 2 MiB, including sizes near each limit. After each
// row, it changes the memory that Zig's text is in, as other calls can, so
// nothing can be left there to copy later.
func TestText(t *testing.T) {
	requireZig(t)
	near := []uint32{0, 1, 2, 100, 340, 512, 682, 1024, 2048, 4096, 8192, 16 << 10, 32 << 10, 43690, 64 << 10, 128 << 10}
	for seed := range uint64(60) {
		rng := rand.New(rand.NewPCG(seed, 1))
		sizes := make([]uint32, rng.IntN(200))
		for i := range sizes {
			switch rng.IntN(int(2 + seed%8)) {
			case 0:
				sizes[i] = uint32(max(0, int(near[rng.IntN(len(near))])+rng.IntN(5)-2))
			case 1:
				sizes[i] = uint32(rng.IntN(3000))
			default:
				sizes[i] = uint32(rng.IntN(30))
			}
		}
		if seed%10 == 0 {
			sizes = append(sizes, 2<<20, 1, 2<<20)
		}
		buf := make([]byte, 2<<20)
		it := &texts{sizes: unsafe.SliceData(sizes), len: uint64(len(sizes)), buf: &buf[0]}
		if seed%3 == 1 {
			it.failAt = uint64(1 + rng.IntN(len(sizes)+1))
		}
		want := len(sizes)
		if it.failAt != 0 && it.failAt <= uint64(len(sizes)) {
			want = int(it.failAt) - 1
		}
		var got []TextsRow
		var err error
		for r, rowErr := range Texts(unsafe.Pointer(it)) {
			if rowErr != nil {
				err = rowErr
				continue
			}
			got = append(got, r)
			n := len(r.A)
			clear(buf[:min(len(buf), n+100)])
		}
		runtime.KeepAlive(sizes)
		if len(got) != want || (err != nil) != (want < len(sizes)) || err != nil && !errors.Is(err, Error("AtFailAt")) {
			t.Fatalf("seed %d: got %d rows and %v, want %d of %d", seed, len(got), err, want, len(sizes))
		}
		runtime.GC()
		for i, r := range got {
			text := strings.Repeat(string(rune('a'+(i+1)%26)), int(sizes[i]))
			if r.I != uint64(i+1) || r.A != text || r.B != "b" || r.C != text[:len(text)/2] {
				t.Fatalf("seed %d: row %d, of %d bytes, is wrong", seed, i, sizes[i])
			}
		}
	}
}

func TestEveryType(t *testing.T) {
	requireZig(t)
	e := make([]uint64, (EchoSize()+7)/8)
	p := unsafe.Pointer(&e[0])
	for _, row := range []Everything{
		{M: 1},
		{math.MinInt8, math.MaxUint64, math.MaxUint8, math.MinInt16, true, math.MaxUint16, math.MaxFloat32, math.MinInt,
			math.MinInt32, "text", math.MaxUint, math.SmallestNonzeroFloat64, 5, math.MaxUint32, math.MinInt64},
		{-1, 2, 3, -4, false, 6, -7.5, -8, -9, "", 11, -12.25, 2, 14, -15},
	} {
		Put(p, slices.Values([]Everything{row}))
		var got []Everything
		for r := range Echo(p) {
			got = append(got, r)
		}
		row.J = "kept"
		if !slices.Equal(got, []Everything{row}) {
			t.Errorf("got %+v, want %+v", got, row)
		}
	}
	// Level has no 3, and Zig code must never see a value an enum cannot have.
	mustPanic(t, "the value of m is not in streams.Level", func() { Put(p, slices.Values([]Everything{{M: 3}})) })
}

func numbers(n int) iter.Seq[Row] {
	return func(yield func(Row) bool) {
		for i := range n {
			if !yield(Row{int64(i)}) {
				return
			}
		}
	}
}

func TestInput(t *testing.T) {
	requireZig(t)
	for n := range 300 {
		for _, failAt := range []int{0, 1, n / 2, n, n + 1} {
			s := &sum{failAt: uint64(failAt)}
			pulled := 0
			ran, err := AddNumbers(unsafe.Pointer(s), func(yield func(Row) bool) {
				for r := range numbers(n) {
					pulled++
					if !yield(r) {
						return
					}
				}
			})
			want := n
			if failAt > 0 && failAt <= n {
				want = failAt - 1
			}
			if ran != want || s.rows != uint64(want) || s.total != int64(want*(want-1)/2) ||
				(err != nil) != (want < n) || err != nil && !errors.Is(err, Error("AtFailAt")) {
				t.Fatalf("%d rows, failing at %d: %d succeeded, %v, %+v", n, failAt, ran, err, *s)
			}
			if pulled > want+64 {
				t.Fatalf("after row %d failed, it took %d", failAt, pulled)
			}
		}
	}

	// Batches have at most 64 rows, or about 64 KiB of text, and with
	// max_rows = 1, none wait.
	s := &sum{}
	n := uint64(0)
	AddNumbers(unsafe.Pointer(s), func(yield func(Row) bool) {
		for r := range numbers(500) {
			if s.rows != n/64*64 {
				t.Fatalf("%d rows have run before row %d", s.rows, n)
			}
			n++
			yield(r)
		}
	})
	s, n = &sum{}, 0
	AddSingly(unsafe.Pointer(s), func(yield func(Row) bool) {
		for r := range numbers(100) {
			if s.rows != n {
				t.Fatalf("with max_rows = 1, %d rows have run before row %d", s.rows, n)
			}
			n++
			yield(r)
		}
	})
	var totals Totals
	n = 0
	totals.Add(func(yield func(Entry) bool) {
		for range 100 {
			if totals.Entries != n/7*7 {
				t.Fatalf("%d large rows have run before row %d", totals.Entries, n)
			}
			n++
			yield(Entry{Level: 1, Source: "s", Message: strings.Repeat("m", 10_000)})
		}
	})
	if totals.Entries != 100 || totals.Bytes != 100*10_001 {
		t.Errorf("unexpected totals: %+v", totals)
	}
}

// If the caller's own code panics, the rows Zig has not had are dropped.
func TestInputCallerPanics(t *testing.T) {
	requireZig(t)
	s := &sum{}
	mustPanic(t, "mine", func() {
		AddNumbers(unsafe.Pointer(s), func(yield func(Row) bool) {
			for r := range numbers(100) {
				yield(r)
			}
			panic("mine")
		})
	})
	if s.rows != 64 {
		t.Errorf("%d rows ran", s.rows)
	}
}

func TestZigPanics(t *testing.T) {
	requireZig(t)
	for _, at := range []uint64{1, 2, 5, 6, 100} {
		rows := Count(unsafe.Pointer(&counter{last: 200, panicAt: at}))
		mustPanic(t, "at panic_at", func() {
			for r := range rows {
				if r.N >= at {
					t.Fatalf("got row %d", r.N)
				}
			}
		})
		// It must not look as if the rows ended.
		mustPanic(t, "used after it panicked", func() {
			for range rows {
			}
		})

		s := &sum{panicAt: at}
		mustPanic(t, "at panic_at", func() { AddNumbers(unsafe.Pointer(s), numbers(200)) })
		if s.rows != at-1 {
			t.Errorf("%d rows ran before the panic, want %d", s.rows, at-1)
		}
	}
}

// Many streams at once, with strings made as they go, during garbage
// collections.
func TestConcurrent(t *testing.T) {
	requireZig(t)
	done := make(chan struct{})
	collected := make(chan struct{})
	go func() {
		defer close(collected)
		for {
			select {
			case <-done:
				return
			default:
				runtime.GC()
			}
		}
	}()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 20 {
				n := 50 * (g + 1)
				var totals Totals
				var log strings.Builder
				added, err := totals.Add(func(yield func(Entry) bool) {
					for j := range n {
						e := Entry{Level: 1, Source: fmt.Sprint("s", i), Message: fmt.Sprint("message ", g, " ", j)}
						fmt.Fprintf(&log, "1 0 %s: %s\n", e.Source, e.Message)
						if !yield(e) {
							return
						}
					}
				})
				if added != n || err != nil {
					t.Errorf("added %d, %v", added, err)
				}
				var kept []Entry
				for e, err := range ParseLog(log.String()) {
					if err != nil {
						t.Errorf("parsing: %v", err)
					}
					kept = append(kept, e)
				}
				var bytes uint64
				for j, e := range kept {
					if want := fmt.Sprint("message ", g, " ", j); e.Message != want || e.Source != fmt.Sprint("s", i) {
						t.Errorf("got %+v, want %q", e, want)
					}
					bytes += uint64(len(e.Source) + len(e.Message))
				}
				if bytes != totals.Bytes {
					t.Errorf("read %d bytes, added %d", bytes, totals.Bytes)
				}
			}
		})
	}
	wg.Wait()
	close(done)
	<-collected
}

func TestAllocations(t *testing.T) {
	requireZig(t)
	c := &counter{last: 10_000}
	if n := testing.AllocsPerRun(10, func() {
		c.n = 0
		for range Count(unsafe.Pointer(c)) {
		}
	}); n > 10 {
		t.Errorf("reading 10,000 rows took %v allocations", n)
	}
	s := &sum{}
	if n := testing.AllocsPerRun(10, func() { AddNumbers(unsafe.Pointer(s), numbers(10_000)) }); n > 8 {
		t.Errorf("adding 10,000 rows took %v allocations", n)
	}
	log := strings.Repeat("1 2 source: a message\n", 10_000)
	if n := testing.AllocsPerRun(10, func() {
		for range ParseLog(log) {
		}
	}); n > 1000 {
		// One for each batch, which are smaller on a slow machine.
		t.Errorf("reading 10,000 rows with text took %v allocations", n)
	}
}

func BenchmarkStream(b *testing.B) {
	requireZig(b)
	for _, n := range []uint64{1, 10, 1000} {
		b.Run(fmt.Sprintf("%d rows", n), func(b *testing.B) {
			c := &counter{last: n}
			for b.Loop() {
				c.n = 0
				for range Count(unsafe.Pointer(c)) {
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(n), "ns/row")
		})
	}
	b.Run("1000 rows singly", func(b *testing.B) {
		c := &counter{last: 1000}
		for b.Loop() {
			c.n = 0
			for range CountSingly(unsafe.Pointer(c)) {
			}
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/1000, "ns/row")
	})
}

func BenchmarkForEach(b *testing.B) {
	requireZig(b)
	rows := slices.Collect(numbers(1000))
	s := &sum{}
	for name, add := range map[string]func(unsafe.Pointer, iter.Seq[Row]) (int, error){"batches": AddNumbers, "singly": AddSingly} {
		b.Run("1000 rows in "+name, func(b *testing.B) {
			for b.Loop() {
				add(unsafe.Pointer(s), slices.Values(rows))
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/1000, "ns/row")
		})
	}
}

// Errors that only streams and bulk input return have constants too.
func TestErrorConstants(t *testing.T) {
	requireZig(t)
	for text, want := range map[string]error{
		"1":                  ErrMissingTime,
		"1 1.5":              ErrMissingSource,
		"x 1.5 disk: full":   ErrInvalidCharacter,
		"9 1.5 disk: full":   ErrUnknownLevel,
		"256 1.5 disk: full": ErrOverflow,
	} {
		for _, err := range ParseLog(text) {
			if err != want {
				t.Errorf("parsing %q gives %v, want %v", text, err, want)
			}
		}
	}
	var totals Totals
	if _, err := totals.Add(slices.Values([]Entry{{Level: 1, Source: "disk"}})); err != ErrEmptyMessage {
		t.Errorf("adding an entry with no message gives %v", err)
	}
}
