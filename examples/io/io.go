// Package io shows functions that take a std.Io. In Go, they take a context,
// which cancels them, and their tasks run on goroutines. io.zig is the Zig
// source, and zigo.go and __zigo__ are generated from it.
package io

//go:generate go run ../.. io.zig
