// Package words is a zigo example of a library whose Go API is partly
// handwritten. In words.zig, the pub declarations whose names start with an
// underscore are private in Go, so only this file can use them: Count and
// CountLines wrap them. zigo.go and __zigo__ are generated.
package words

//go:generate go run ../.. words.zig

// Count counts the words in text. If max is not 0, it leaves out longer
// words.
func Count(text string, max uint64) Counts {
	o := options{Mode: modeWords}
	if max > 0 {
		o.Limit.Max = &max
	}
	return count(text, o)
}

// CountLines counts the lines in text that are not empty.
func CountLines(text string) Counts {
	return count(text, options{Mode: modeLines})
}

// CountMost counts the words in text, or its lines if it has more of those.
func CountMost(text string) Counts {
	return count(text, options{Mode: bestMode(text)})
}
