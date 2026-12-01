//go:build !zigo_no_io

package zig

import "context"

// CanceledBy returns why ctx ended, if it has and err is Zig's
// error.Canceled, and otherwise err. Generated code uses it.
func CanceledBy(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil && err.Error() == "Canceled" {
		return ctx.Err()
	}
	return err
}
