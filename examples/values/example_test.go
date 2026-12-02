//go:build (linux || darwin) && (amd64 || arm64)

package values_test

import (
	"fmt"

	"github.com/sprisa/zigo/examples/values"
)

var items = []values.Item{
	{Name: "mug", Size: values.SizeSmall, Count: 4, Price: new(uint32(1200))},
	{Name: "lamp", Size: values.SizeLarge, Count: 1, Price: new(uint32(4500))},
	{Name: "spoon", Size: values.SizeSmall, Count: 12}, // No price: a nil *uint32.
}

func ExampleSummarize() {
	summary, err := values.Summarize(items)
	fmt.Println(summary.Total, summary.Unpriced, err)
	// Output: 9300 [spoon] <nil>
}

func ExampleMost() {
	// A Zig optional result is a value and a bool, as for a map.
	item, ok := values.Most(items, values.SizeSmall)
	fmt.Println(item.Name, ok)
	_, ok = values.Most(items, values.SizeMedium)
	fmt.Println(ok)
	// Output:
	// spoon true
	// false
}
