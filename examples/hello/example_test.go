//go:build (linux || darwin) && (amd64 || arm64)

package hello_test

import (
	"errors"
	"fmt"

	"github.com/sprisa/zigo/examples/hello"
)

func ExampleSum() {
	total, err := hello.Sum("1,2,3")
	fmt.Println(total, err)

	// Zig's errors are Go errors, with a constant for each.
	_, err = hello.Sum("1,two")
	fmt.Println(errors.Is(err, hello.ErrInvalidCharacter))
	// Output:
	// 6 <nil>
	// true
}

func ExampleGreet() {
	greeting, err := hello.Greet("Gopher")
	fmt.Println(greeting, err)
	// Output: Hello, Gopher! <nil>
}
