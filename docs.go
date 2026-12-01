package main

import (
	"debug/dwarf"
	_ "embed"
	"errors"
	"fmt"
	"go/doc/comment"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Zig's doc comments become Go's. Debug info does not have them, but says
// where each function is. docs.zig finds its comment there, and those of the
// errors that its return type has.

// docsSource is the source of the program that finds comments.
//
//go:embed docs.zig
var docsSource []byte

// sourcePosition is where a function is declared, from its debug info.
type sourcePosition struct {
	file string
	line int64
	name string
}

// debugUnit is a compile unit, whose functions' files are numbers.
type debugUnit struct {
	d     *dwarf.Data
	entry *dwarf.Entry
	files []*dwarf.LineFile // Set by position.
}

// position returns where a function in the unit is declared. It is empty if
// the debug info does not say.
func (u *debugUnit) position(entry *dwarf.Entry) (sourcePosition, error) {
	if u.entry == nil {
		return sourcePosition{}, nil
	}
	entry, err := origin(u.d, entry)
	if err != nil {
		return sourcePosition{}, err
	}
	if u.files == nil {
		lines, err := u.d.LineReader(u.entry)
		if err != nil {
			return sourcePosition{}, err
		}
		if lines == nil {
			return sourcePosition{}, nil
		}
		u.files = lines.Files()
	}
	file, ok := entry.Val(dwarf.AttrDeclFile).(int64)
	if !ok || file < 0 || int(file) >= len(u.files) || u.files[file] == nil {
		return sourcePosition{}, nil
	}
	p := sourcePosition{file: u.files[file].Name}
	p.line, _ = entry.Val(dwarf.AttrDeclLine).(int64)
	p.name, _ = entry.Val(dwarf.AttrName).(string)
	return p, nil
}

// libraryDocs are the comments in a library's Zig code.
type libraryDocs struct {
	functions map[string]string // By the function's symbol.
	errors    map[string]string // By the error's name.
	// types are by the type's name in debug info, and so are fields, which
	// are then by the field's or enum value's name.
	types  map[string]string
	fields map[string]map[string]string
	// names are the types' names in the library's own file, if it has them,
	// by the name in debug info.
	names map[string]string
	// parameters are the names of functions' parameters, by the function's
	// symbol.
	parameters map[string][]string
	warnings   []string
}

// typeComment is the Go comment for t, from its one in Zig, or nil.
func (d libraryDocs) typeComment(t *cType) []string { return goComment(t.goName, d.types[t.name]) }

// setParameterNames sets the names of pub functions' parameters. Debug info
// can leave out some that are not used.
func (d libraryDocs) setParameterNames(exports []export) {
	for i := range exports {
		e := &exports[i]
		if names := d.parameters[e.name]; e.function != nil && len(names) == len(e.function.params) {
			e.parameterNames = names
		}
	}
}

// readDocs finds the comments for exports, and their types, which are at
// positions. main is the library's file, and modules are what it imports.
func readDocs(work, cacheDir, zigVersion, main string, modules buildModules, exports []export, positions map[string]sourcePosition) (libraryDocs, error) {
	if modules.count == 0 {
		modules.count, modules.list = 1, main+"\x00\x00"
	}
	var input strings.Builder
	fmt.Fprintf(&input, "%d\x00%s", modules.count, modules.list)
	for _, e := range exports {
		name := ""
		if e.function != nil {
			name = e.function.name
		}
		fmt.Fprintf(&input, "function\x00%s\x00%s\x00%d\x00%s\x00", name, e.position.file, e.position.line, e.position.name)
	}
	types := typesWithNames(exports)
	for _, name := range types {
		p := positions[name]
		fmt.Fprintf(&input, "type\x00\x00%s\x00%d\x00%s\x00", p.file, p.line, name)
	}
	file := filepath.Join(work, "docs-input")
	if err := os.WriteFile(file, []byte(input.String()), 0o644); err != nil {
		return libraryDocs{}, err
	}
	helper, err := helperProgram(cacheDir, zigVersion, "docs", docsSource)
	if err != nil {
		return libraryDocs{}, err
	}
	found, err := output("read comments", helper, file)
	if err != nil {
		return libraryDocs{}, fmt.Errorf("reading comments: %w", err)
	}
	return readDocRecords(found, exports, types)
}

// typesWithNames returns the names of exports' structs and enums.
func typesWithNames(exports []export) []string {
	names := map[string]bool{}
	var visit func(t *cType)
	visit = func(t *cType) {
		switch {
		case t == nil || t.kind == cOuter:
			return
		case t.elem != nil:
			visit(t.elem)
		case t.kind != cScalar && t.name != "":
			names[t.name] = true
		}
		for _, f := range t.fields {
			visit(f.typ)
		}
	}
	for _, e := range exports {
		if e.function == nil {
			continue
		}
		visit(e.function.result.typ)
		for _, p := range e.function.params {
			visit(p.typ)
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// readDocRecords reads docs.zig's output for exports, and then types.
func readDocRecords(records string, exports []export, types []string) (libraryDocs, error) {
	docs := libraryDocs{
		functions: map[string]string{}, errors: map[string]string{}, types: map[string]string{},
		fields: map[string]map[string]string{}, names: map[string]string{}, parameters: map[string][]string{},
	}
	malformed := errors.New("the comments that zigo found are malformed")
	fields := strings.Split(records, "\x00")
	// After the last 0.
	fields = fields[:len(fields)-1]
	if len(fields)%4 != 0 {
		return docs, malformed
	}
	sets := map[string]string{}
	// The comments that functions have for each error, with those functions.
	found := map[string]map[string][]string{}
	for ; len(fields) > 0; fields = fields[4:] {
		kind, name, text := fields[0], fields[2], fields[3]
		if kind == "set" {
			sets[name] = text
			continue
		}
		i, err := strconv.Atoi(fields[1])
		if err != nil || i < 0 || i >= len(exports)+len(types) {
			return docs, malformed
		}
		if i >= len(exports) {
			typ := types[i-len(exports)]
			switch kind {
			case "type":
				docs.types[typ] = text
			case "name":
				docs.names[typ] = name
			case "field":
				if docs.fields[typ] == nil {
					docs.fields[typ] = map[string]string{}
				}
				docs.fields[typ][name] = text
			default:
				return docs, malformed
			}
			continue
		}
		e := exports[i]
		switch {
		case kind == "function":
			docs.functions[e.name] = text
		case kind == "parameter":
			docs.parameters[e.name] = append(docs.parameters[e.name], name)
		case kind != "error":
			return docs, malformed
		case e.function != nil && slices.Contains(e.function.errors, name):
			if found[name] == nil {
				found[name] = map[string][]string{}
			}
			found[name][text] = append(found[name][text], e.zigName())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if len(found[name]) == 1 {
			for text := range found[name] {
				docs.errors[name] = text
			}
		} else if sets[name] == "" {
			var functions []string
			for _, names := range found[name] {
				functions = append(functions, slices.Min(names))
			}
			slices.Sort(functions)
			docs.warnings = append(docs.warnings, fmt.Sprintf("error.%s has different comments for %s, so its constant has none.\n"+
				"To choose one, put it in a pub error set in the library's file", name, strings.Join(functions, " and ")))
		}
	}
	maps.Copy(docs.errors, sets)
	return docs, nil
}

var (
	heading   = regexp.MustCompile(`^#{1,6} +(.*)$`)
	listItem  = regexp.MustCompile(`^\s*([-*+]|[0-9]+[.)]) +(.*)$`)
	codeFence = regexp.MustCompile("^\\s*(```+|~~~+)")
)

// goComment turns the Zig comment of what is called name in Go into lines of
// a Go one, as gofmt writes them, without the // before each. Zig's comments
// are Markdown.
func goComment(name, text string) []string {
	var b strings.Builder
	line := func(prefix, text string) {
		// Go only sees a list or code after something that is not indented.
		text = strings.TrimRight(prefix+text, " \t")
		if strings.TrimSpace(b.String()) == "" && text != "" && strings.ContainsRune(" \t", rune(text[0])) {
			b.WriteString(name + ":\n\n")
		}
		b.WriteString(text + "\n")
	}
	fence, inList := "", false
	for text := range strings.SplitSeq(text, "\n") {
		text = strings.TrimRight(strings.TrimPrefix(text, " "), " \t\r")
		marker := codeFence.FindStringSubmatch(text)
		item := listItem.FindStringSubmatch(text)
		switch {
		case fence != "":
			// Go's code is indented instead.
			if marker != nil && strings.TrimSpace(text) == marker[1] && strings.HasPrefix(marker[1], fence) {
				fence = ""
				line("", "")
			} else {
				line("\t", text)
			}
		case marker != nil:
			fence, inList = marker[1], false
			line("", "")
		case item != nil:
			// Go's lists must be indented, and cannot have others in them.
			if !inList {
				line("", "")
			}
			inList = true
			line("  ", item[1]+" "+item[2])
		case text == "":
			line("", "")
		case heading.MatchString(text):
			// Go's have one level.
			inList = false
			line("", "\n# "+heading.FindStringSubmatch(text)[1]+"\n")
		case inList && (strings.HasPrefix(text, " ") || !strings.HasSuffix(b.String(), "\n\n")):
			line("    ", strings.TrimSpace(text))
		default:
			inList = false
			// Go's code can be indented by less than Markdown's.
			if trimmed := strings.TrimLeft(text, " "); len(text)-len(trimmed) < 4 && !strings.HasPrefix(trimmed, "\t") {
				text = trimmed
			}
			line("", text)
		}
	}
	var p comment.Parser
	formatted := string((&comment.Printer{}).Comment(p.Parse(b.String())))
	if formatted == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(formatted, "\n"), "\n")
}

// nameFirst makes a function's comment start with its name, as Go's do, if
// that cannot make it read badly: "Clones src" becomes "Clone clones src" for
// a function called clone.
//
// It only changes a first word that is the function's name in Zig, or the
// first word in the name, as a verb with an s, or "Returns". Other words can
// be something else, such as nouns, so it leaves their comments as they are.
func nameFirst(text, zigName, goName string) string {
	text = strings.TrimLeft(text, " \t\r\n")
	end := strings.IndexFunc(text, unicode.IsSpace)
	if end < 0 {
		return text
	}
	word, rest := text[:end], text[end:]
	if word == zigName {
		return goName + rest
	}
	if word != "Returns" && !strings.EqualFold(word, withS(firstWord(zigName))) || !unicode.IsUpper(rune(word[0])) {
		return text
	}
	if next := strings.Fields(rest); len(next) == 0 || slices.Contains(afterNouns, next[0]) {
		return text
	}
	return goName + " " + strings.ToLower(word) + rest
}

// afterNouns are words that mean that the one before is a noun, as in "Lists
// are sorted".
var afterNouns = []string{"are", "can", "cannot", "could", "do", "had", "have", "may", "might", "must", "of", "should", "were", "which", "will", "would"}

// firstWord returns the first word in a Zig function's name, such as create
// in createFile or create_file.
func firstWord(name string) string {
	name = strings.TrimLeft(name, "_")
	for i, r := range name {
		if i > 0 && (r == '_' || unicode.IsUpper(r)) {
			return name[:i]
		}
	}
	return name
}

// withS returns the form of a verb that goes after it, such as copies.
func withS(verb string) string {
	last, size := utf8.DecodeLastRuneInString(verb)
	switch {
	case verb == "":
		return ""
	case last == 'y' && len(verb) > 1 && !strings.ContainsRune("aeiou", rune(verb[len(verb)-2])):
		return verb[:len(verb)-size] + "ies"
	case strings.ContainsRune("sxzo", last), strings.HasSuffix(verb, "ch"), strings.HasSuffix(verb, "sh"):
		return verb + "es"
	}
	return verb + "s"
}
