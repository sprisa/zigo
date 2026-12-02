//go:build (linux || darwin) && (amd64 || arm64)

package streams_test

import (
	"fmt"

	"github.com/sprisa/zigo/examples/streams"
)

func ExampleParseLog() {
	log := "1 web: started\n2 disk: almost full\n3 web: crashed\nbad line"
	for entry, err := range streams.ParseLog(log) {
		if err != nil {
			fmt.Println(err)
			break
		}
		fmt.Println(entry.Line, entry.Level, entry.Source, entry.Message)
	}
	// Output:
	// 1 1 web started
	// 2 2 disk almost full
	// 3 3 web crashed
	// InvalidCharacter
}
