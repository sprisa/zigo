// Command readme is go.mitchellh.com/libghostty's README example, unchanged
// except for the import path: it runs libghostty-vt through zigo, so it
// builds with CGO_ENABLED=0 into a static binary.
package main

import (
	"fmt"
	"log"

	libghostty "github.com/sprisa/zigo/examples/ghostty"
)

func main() {
	term, err := libghostty.NewTerminal(libghostty.WithSize(80, 24))
	if err != nil {
		log.Fatal(err)
	}
	defer term.Close()

	// Feed VT data — bold green "world", then plain text.
	fmt.Fprintf(term, "Hello, \033[1;32mworld\033[0m!\r\n")

	// Format the terminal contents as plain text.
	f, err := libghostty.NewFormatter(term,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterTrim(true),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()

	output, _ := f.FormatString()
	fmt.Println(output) // Hello, world!
}
