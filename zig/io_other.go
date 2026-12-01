//go:build !((linux || darwin) && (amd64 || arm64)) && !zigo_no_io

package zig

import "context"

// CallIO calls a function that has a std.Io.
func (l *Library) CallIO(ctx context.Context, fn uintptr, args ...uintptr) uintptr {
	panic(ErrUnsupported)
}
