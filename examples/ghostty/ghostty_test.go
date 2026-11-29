package ghostty

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func requireZig(t testing.TB) {
	t.Helper()
	if !Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func newTerminal(t testing.TB, cols, rows uint16) *Terminal {
	t.Helper()
	term, err := NewTerminal(WithSize(cols, rows))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	return term
}

func plainText(t testing.TB, term *Terminal) string {
	t.Helper()
	f, err := NewFormatter(term, WithFormatterFormat(FormatterFormatPlain), WithFormatterTrim(true))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := f.FormatString()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// go.mitchellh.com/libghostty's README example.
func TestReadmeExample(t *testing.T) {
	requireZig(t)
	term := newTerminal(t, 80, 24)
	fmt.Fprintf(term, "Hello, \033[1;32mworld\033[0m!\r\n")
	if got := plainText(t, term); got != "Hello, world!" {
		t.Fatalf("PlainText() = %q, want %q", got, "Hello, world!")
	}
}

func TestCursorAndWrapping(t *testing.T) {
	requireZig(t)
	term := newTerminal(t, 10, 5)
	// Carriage return overwrites; a long line wraps at 10 columns; ESC[2J
	// clears the screen and ESC[H homes the cursor.
	fmt.Fprint(term, "junk\033[2J\033[Habc\rX\r\n0123456789wrap")
	want := "Xbc\n0123456789\nwrap"
	if got := plainText(t, term); got != want {
		t.Fatalf("PlainText() = %q, want %q", got, want)
	}
}

func TestLargeOutput(t *testing.T) {
	requireZig(t)
	term := newTerminal(t, 80, 24)
	var b bytes.Buffer
	for i := range 10000 {
		fmt.Fprintf(&b, "\033[3%dmline %d\033[0m\r\n", i%8, i)
	}
	term.Write(b.Bytes())
	got := plainText(t, term)
	lines := strings.Split(got, "\n")
	if last := lines[len(lines)-1]; last != "line 9999" {
		t.Fatalf("last line %q, want %q", last, "line 9999")
	}
}

// Separate terminals on separate goroutines, through Ghostty's default
// allocator, whose per-thread state lives in a threadlocal variable.
func TestConcurrentTerminals(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := range 8 {
		wg.Go(func() {
			for i := range 20 {
				term, err := NewTerminal(WithSize(40, 10))
				if err != nil {
					errs <- err
					return
				}
				want := fmt.Sprintf("goroutine %d, terminal %d", g, i)
				fmt.Fprint(term, want)
				var got string
				f, err := NewFormatter(term)
				if err == nil {
					got, err = f.FormatString()
					f.Close()
				}
				term.Close()
				if err != nil || got != want {
					errs <- fmt.Errorf("got %q, %v; want %q", got, err, want)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestClosed(t *testing.T) {
	requireZig(t)
	term, err := NewTerminal(WithSize(10, 2))
	if err != nil {
		t.Fatal(err)
	}
	term.Close()
	if _, err := term.Write([]byte("x")); err != errClosed {
		t.Fatalf("Write after Close: %v", err)
	}
}

func TestFormats(t *testing.T) {
	requireZig(t)
	term := newTerminal(t, 20, 2)
	fmt.Fprint(term, "\033[1mbold\033[0m  ")
	for _, c := range []struct {
		format OutputFormat
		trim   bool
		want   string
	}{
		{FormatterFormatPlain, true, "bold"},
		{FormatterFormatPlain, false, "bold  "},
	} {
		f, err := NewFormatter(term, WithFormatterFormat(c.format), WithFormatterTrim(c.trim))
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.FormatString()
		f.Close()
		if err != nil || got != c.want {
			t.Errorf("format %d, trim %v: got %q, %v; want %q", c.format, c.trim, got, err, c.want)
		}
	}
	f, err := NewFormatter(term, WithFormatterFormat(FormatterFormatHTML))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if html, err := f.FormatString(); err != nil || !strings.Contains(html, "bold") || !strings.Contains(html, "<") {
		t.Errorf("HTML output %q, %v", html, err)
	}
}

func BenchmarkWrite(b *testing.B) {
	requireZig(b)
	term := newTerminal(b, 80, 24)
	line := []byte("\033[1;32mhello\033[0m world, this is a line of terminal output\r\n")
	b.SetBytes(int64(len(line)))
	for range b.N {
		term.Write(line)
	}
}
