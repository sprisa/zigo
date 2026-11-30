package libc

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// libc copies the environment at the first call.
	os.Setenv("ZIGO_LIBC_TEST", "from Go")
	os.Exit(m.Run())
}

func requireZig(t testing.TB) {
	t.Helper()
	if !Available() {
		t.Skip("zigo does not support this platform")
	}
}

func cString(s string) *uint8 {
	return &append([]byte(s), 0)[0]
}

// underLoad runs f on several goroutines while others allocate, so that the
// garbage collector keeps interrupting threads with signals.
func underLoad(goroutines int, f func(g int)) {
	stop := make(chan struct{})
	var load, work sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		load.Go(func() {
			var keep []byte
			for {
				select {
				case <-stop:
					runtime.KeepAlive(keep)
					return
				default:
					keep = make([]byte, 1<<14)
				}
			}
		})
	}
	for g := range goroutines {
		work.Go(func() { f(g) })
	}
	work.Wait()
	close(stop)
	load.Wait()
}

func TestBasics(t *testing.T) {
	requireZig(t)
	if !ConstructorRan() {
		t.Error("the library's constructor did not run")
	}
	number, buf := 3.14159, make([]byte, 64)
	if n := Format(buf, &number); string(buf[:max(n, 0)]) != "3.142|ok|42|1099511627776" {
		t.Errorf("snprintf wrote %q", buf[:max(n, 0)])
	}
	// On macOS, libSystem has the environment the program started with.
	name, want := "ZIGO_LIBC_TEST", "from Go"
	if runtime.GOOS == "darwin" {
		name, want = "HOME", os.Getenv("HOME")
		buf = make([]byte, len(want)+1)
	}
	if n := Env(cString(name), buf); string(buf[:max(n, 0)]) != want {
		t.Errorf("getenv returned %d, %q, want %q", n, buf[:max(n, 0)], want)
	}
	if n := Env(cString("ZIGO_LIBC_UNSET"), buf); n != -1 {
		t.Errorf("getenv of an unset variable returned %d", n)
	}
	Parse(cString("-1.25e3"), &number)
	if number != -1250 {
		t.Errorf("strtod returned %v", number)
	}
	if e := OpenErrno(); e != 2 {
		t.Errorf("errno is %d, want ENOENT", e)
	}
	for range 10 {
		if !ThreadSpecific() {
			t.Error("thread-specific data does not work")
		}
	}
	if !MallocLimits() {
		t.Error("malloc accepted an impossible size, or returned a bad block for size 0")
	}
}

// Each call has its own errno, however many run at once.
func TestErrnoPerCall(t *testing.T) {
	requireZig(t)
	underLoad(32, func(g int) {
		for i := range 20 {
			want := int32(1000 + 100*g + i)
			if got := KeepErrno(want, 100); got != 0 {
				t.Errorf("errno was %d, want %d", got, want)
				return
			}
		}
	})
}

func TestMutex(t *testing.T) {
	requireZig(t)
	const goroutines, each = 16, 2000
	before := CountLocked(0)
	underLoad(goroutines, func(int) { CountLocked(each) })
	if got := CountLocked(0) - before; got != goroutines*each {
		t.Errorf("counted %d, want %d", got, goroutines*each)
	}
}

// Regression test: musl leaves its streams unlocked until the program starts
// a thread, which never happens here, so calls writing to one stream mixed
// up its buffer.
func TestStreamLocking(t *testing.T) {
	requireZig(t)
	path := filepath.Join(t.TempDir(), "out")
	if !OpenFile(cString(path)) {
		t.Fatal("fopen failed")
	}
	const goroutines, each = 16, 2000
	var wg sync.WaitGroup
	for g := range uint32(goroutines) {
		wg.Go(func() { WriteLines(g, each) })
	}
	wg.Wait()
	if !CloseFile() {
		t.Fatal("fclose failed")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	next := map[int]int{}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	for _, line := range lines {
		var g, i int
		if _, err := fmt.Sscanf(string(line), "<%d:%d:abcdefghijklmnopqrstuvwxyz>", &g, &i); err != nil {
			t.Fatalf("damaged line %q", line)
		}
		if i != next[g] {
			t.Fatalf("line %d from writer %d, want %d", i, g, next[g])
		}
		next[g]++
	}
	if len(lines) != goroutines*each {
		t.Errorf("%d lines, want %d", len(lines), goroutines*each)
	}
}

// Threads that libc started would run outside Go's control.
func TestThreadsRefused(t *testing.T) {
	requireZig(t)
	if got := StartThread(); got != Enosys() {
		t.Errorf("pthread_create returned %d, want ENOSYS", got)
	}
	if !ThreadIdMatches() {
		t.Error("gettid did not return the kernel's thread ID")
	}
}

// Functions that would end the process, or signal it, become Go panics.
func TestPanics(t *testing.T) {
	requireZig(t)
	for _, c := range []struct {
		f    func()
		want string
	}{
		{CallAbort, "C code called abort"},
		{AbortInQsort, "C code called abort"},
		{CallExit, "C code called exit(3)"},
		// Regression test: libc's thread IDs once started at 1, so raise
		// could signal another process's thread.
		{CallRaise, "C code called raise(6)"},
		{CallAssert, "C assertion failed: 1 == 2 (example.c:7: check)"},
	} {
		for range 50 {
			func() {
				defer func() {
					r := recover()
					err, _ := r.(error)
					var p *Panic
					if !errors.As(err, &p) || !strings.HasPrefix(p.Message, c.want) {
						t.Fatalf("recovered %v, want a panic with %q", r, c.want)
					}
					if len(p.Frames) == 0 {
						t.Errorf("%s: the panic has no stack", c.want)
					}
				}()
				c.f()
			}()
		}
	}
	// The library still works.
	if e := OpenErrno(); e != 2 {
		t.Errorf("errno is %d after panics, want ENOENT", e)
	}
}

func TestMalloc(t *testing.T) {
	requireZig(t)
	for _, c := range []struct {
		name  string
		max   uint
		count uint32
	}{
		{"small", 1 << 10, 100_000},
		{"medium", 64 << 10, 20_000}, // Both sides of the 32 KiB limit for small blocks.
		{"large", 16 << 20, 500},     // Both sides of the 8 MiB limit for reuse.
	} {
		t.Run(c.name, func(t *testing.T) {
			underLoad(16, func(g int) {
				if r := StressMalloc(uint64(g+1), c.count, c.max); r != 0 {
					t.Errorf("check %d failed", r)
				}
			})
		})
	}
}

// zigo's own versions of memory and string functions give the right results,
// and do not read other pages.
func TestMemoryFunctions(t *testing.T) {
	requireZig(t)
	if r := CheckMemcmp(); r != 0 {
		t.Errorf("memcmp check %d failed", r)
	}
	if r := CheckStrings(); r != 0 {
		t.Errorf("string check %d failed", r)
	}
}

// Regression test: Zig's strcspn measures the rest of the string each time,
// so finding every match in a string took quadratic time. This would take
// minutes.
func TestStrcspnIsLinear(t *testing.T) {
	requireZig(t)
	const size = 8 << 20
	start := time.Now()
	if got := SearchMatches(size); got != size/8 {
		t.Errorf("found %d matches, want %d", got, size/8)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("searching %d bytes took %v", size, took)
	}
}

func BenchmarkMalloc(b *testing.B) {
	requireZig(b)
	// Blocks over 32 KiB once took an mmap, a munmap and a page fault per
	// page each time.
	for _, size := range []uint{64, 4400, 200_000, 2_000_000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					Churn(size, 100)
				}
			})
		})
	}
}
