// Package io is a zigo example of functions that take a std.Io. In Go, they
// take a context, which cancels them. While they wait, other goroutines can
// use their threads. io.zig is the Zig source; zigo.go and __zigo__ are
// generated. There is no other Go code.
package io

//go:generate go run ../.. io.zig
