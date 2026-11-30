package portable

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/sprisa/zigo/examples/basic"
	"github.com/sprisa/zigo/examples/ghostty"
	"github.com/sprisa/zigo/examples/libc"
	"github.com/sprisa/zigo/examples/threadlocal"
)

func requireZig(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skip("zigo does not support this platform")
	}
}

func TestUnsupported(t *testing.T) {
	if Available() {
		t.Skip("this platform is supported")
	}
	// Each library has its own ErrUnsupported, which are all
	// errors.ErrUnsupported.
	for name, f := range map[string]func(){
		"portable": func() { Divide(1, 1) },
		"basic":    func() { basic.Add(1, 1) },
		"libc":     func() { libc.OpenErrno() },
	} {
		func() {
			defer func() {
				if err, _ := recover().(error); !errors.Is(err, errors.ErrUnsupported) {
					t.Errorf("%s: recovered %v, want errors.ErrUnsupported", name, err)
				}
			}()
			f()
		}()
	}
}

// zigoPanic is what every zigo library's panics have in common.
type zigoPanic interface {
	error
	ZigoPanic() string
}

func recoverPanic(f func()) (p zigoPanic, err error) {
	defer func() {
		err, _ = recover().(error)
		errors.As(err, &p)
	}()
	f()
	return nil, nil
}

// One interface finds panics from any library, including through a wrapped
// error, while each library's own type finds only its own.
func TestPanics(t *testing.T) {
	requireZig(t)
	for _, c := range []struct {
		name, want string
		f          func()
	}{
		{"portable", "division by zero", func() { Divide(1, 0) }},
		{"portable", "C code called abort", CallAbort},
		{"basic", "index out of bounds: index 5, len 3", func() { basic.Lookup(5) }},
		{"libc", "C code called abort", libc.CallAbort},
		{"libc", "C code called exit(3)", libc.CallExit},
		{"threadlocal", "", func() { threadlocal.PanicWithThreadlocal(7) }},
	} {
		p, err := recoverPanic(c.f)
		if p == nil || !strings.HasPrefix(p.ZigoPanic(), c.want) || !strings.HasPrefix(p.Error(), "zig: "+p.ZigoPanic()) {
			t.Errorf("%s: recovered %v, want a panic with %q", c.name, err, c.want)
			continue
		}
		var wrapped zigoPanic
		if !errors.As(fmt.Errorf("wrapped: %w", err), &wrapped) {
			t.Errorf("%s: errors.As does not find a wrapped panic", c.name)
		}
		var own *Panic
		if errors.As(err, &own) != (c.name == "portable") {
			t.Errorf("a panic from %s is portable's: %v", c.name, own != nil)
		}
	}
}

// Each library's calls run on stacks of its own size.
func TestStackSize(t *testing.T) {
	requireZig(t)
	if os.Getenv("ZIGO_OVERFLOW") != "" {
		fmt.Printf("%d KiB of stack did not overflow\n", UseStack(9<<10))
		return
	}
	// Far more than the default of 1 MiB. UseStack measures what it really
	// used: the compiler once shrank its frames from 1 KiB to 32 bytes.
	for range 4 {
		if got := UseStack(7 << 10); got < 7<<10 || got >= 8<<10 {
			t.Errorf("used %d KiB of stack, want 7 MiB, and less than 8 MiB", got)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestStackSize$")
	cmd.Env = append(os.Environ(), "ZIGO_OVERFLOW=1")
	out, err := cmd.CombinedOutput()
	// On macOS, it is SIGBUS.
	if err == nil || !strings.Contains(string(out), "SIGSEGV") && !strings.Contains(string(out), "SIGBUS") {
		t.Errorf("overflowing an 8 MiB stack: %v\n%.500s", err, out)
	}
}

// Libraries with different layouts and features, two of which have their
// own libc, run at once. Their panics, stacks and per-thread data must not
// mix.
func TestTogether(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	for g := range 24 {
		wg.Go(func() {
			for i := range 150 {
				switch (g + i) % 8 {
				case 0:
					if got := UseStack(6 << 10); got < 6<<10 {
						t.Errorf("portable.UseStack used %d KiB", got)
					}
				case 1:
					if !KeepLibcState(int32(1000 + g)) {
						t.Error("portable's libc state changed during a call")
					}
				case 2:
					if got := libc.KeepErrno(int32(2000+g), 20); got != 0 {
						t.Errorf("libc's errno became %d", got)
					}
				case 3:
					if got := libc.StressMalloc(uint64(g*1000+i), 200, 1<<18); got != 0 {
						t.Errorf("libc's malloc check %d failed", got)
					}
				case 4:
					if p, err := recoverPanic(CallAbort); p == nil {
						t.Errorf("portable.CallAbort: %v", err)
					}
					if p, err := recoverPanic(libc.CallAssert); p == nil || !strings.Contains(p.ZigoPanic(), "1 == 2") {
						t.Errorf("libc.CallAssert: %v", err)
					}
				case 5:
					if p, err := recoverPanic(func() { threadlocal.PanicWithThreadlocal(uint64(g)) }); p == nil {
						t.Errorf("threadlocal.PanicWithThreadlocal: %v", err)
					}
					if basic.Add(uint64(g), uint64(i)) != uint64(g+i) {
						t.Error("basic.Add is wrong")
					}
				case 6:
					term, err := ghostty.NewTerminal(ghostty.WithSize(20, 2))
					if err != nil {
						t.Error(err)
						return
					}
					fmt.Fprintf(term, "g%d i%d", g, i)
					f, err := ghostty.NewFormatter(term)
					if err != nil {
						t.Error(err)
						return
					}
					if got, err := f.FormatString(); err != nil || strings.TrimSpace(got) != fmt.Sprintf("g%d i%d", g, i) {
						t.Errorf("ghostty formatted %q: %v", got, err)
					}
					f.Close()
					term.Close()
				case 7:
					runtime.GC()
				}
			}
		})
	}
	wg.Wait()
}
