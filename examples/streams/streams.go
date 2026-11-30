// Package streams is a zigo example of streams and bulk input, which pass
// many rows in each call. streams.zig is the Zig source; zigo.go and
// __zigo__ are generated. This file is a small API for the log parser.
package streams

//go:generate go run ../.. streams.zig

import (
	"errors"
	"iter"
	"runtime"
	"unsafe"
)

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }

// ParseLog returns the entries in a log, and an error for the first line that
// is not valid, if any. Each loop over them starts from the beginning.
func ParseLog(text string) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		var p unsafe.Pointer
		if !ParserNew(text, unsafe.Pointer(&p)) {
			yield(Entry{}, errors.New("streams: out of memory"))
			return
		}
		defer ParserFree(p)
		Parse(p)(yield)
	}
}

// Totals are log entries' totals. It matches Totals in streams.zig.
type Totals struct {
	Entries, Urgent, Bytes uint64
	Seconds                float64
	Hash                   uint64
}

// Add adds entries. It returns how many it added before any error.
func (t *Totals) Add(entries iter.Seq[Entry]) (int, error) {
	defer runtime.KeepAlive(t)
	return AddEntries(unsafe.Pointer(t), entries)
}
