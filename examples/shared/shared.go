// Package shared is a zigo example of two libraries, first and second, that
// zigo generates together, from this file's go:generate line. They share one
// copy of zigo's runtime, in __zigo__/zig here.
package shared

//go:generate go run ../.. first/first.zig second/second.zig
