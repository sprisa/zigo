//go:build (linux || darwin) && (amd64 || arm64)

package io_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sprisa/zigo/examples/io"
)

func ExampleCountPrimes() {
	count, err := io.CountPrimes(context.Background(), 1_000_000)
	fmt.Println(count, err)
	// Output: 78498 <nil>
}

func ExampleSleep() {
	// The context cancels what Zig waits for, and Go gets ctx.Err().
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := io.Sleep(ctx, 60_000)
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	// Output: true
}
