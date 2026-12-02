// Package streams shows a stream: Go reads the entries of a log that Zig
// parses, many in each call. streams.zig is the Zig source, and zigo.go and
// __zigo__ are generated from it. This file is a small Go API on top.
package streams

//go:generate go run ../.. streams.zig

import (
	"errors"
	"iter"
	"unsafe"
)

// ParseLog returns the entries in a log, and an error for the first line that
// is not valid, if any.
func ParseLog(text string) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		// The parser is Zig's, so Go has an unsafe.Pointer to it.
		var parser unsafe.Pointer
		if !ParserNew(text, unsafe.Pointer(&parser)) {
			yield(Entry{}, errors.New("streams: out of memory"))
			return
		}
		defer ParserFree(parser)
		Parse(parser)(yield)
	}
}
