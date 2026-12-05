package main

import (
	"debug/dwarf"
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strings"
)

// Each pub fn in the library's file becomes a Go function. Go cannot call it
// itself, so zig/zigo/functions.zig makes a C function that does, which zigo
// handles like any other export. It also makes a description of what the C
// function's debug info does not have, such as the names of errors. The
// parameters' names are in the debug info of the pub fn itself. Its Debug
// builds have a pointer to it, which says which function that is.

const (
	functionPrefix = "zigo_function_"
	sourcePrefix   = "zigo_source_"
)

// zigFunction is a pub fn.
type zigFunction struct {
	name  string
	types string // Describes its types, which must not depend on the platform.
	// fails is whether it can return an error, and optional is whether it can
	// return null, unless its result is a pointer, which can be null itself.
	// With either, the C function returns the error's name, or if there is
	// none, whether the result is null. If out is set, one of its parameters
	// is a pointer to where the result goes. If memory is set, its last is a
	// zig.Memory.
	fails, out, optional, memory bool
	// canceled is whether it can return error.Canceled on any platform.
	canceled bool
	// errors are the names of the errors it can return on any platform, or
	// empty for anyerror. They are sorted.
	errors []string
	params []valueParam
	result valueParam
	// problem is why Go cannot call it, if it cannot.
	problem string
}

// freeMemory is the C function that frees what calls allocate.
const freeMemory = "zigo_free_memory"

// symbol is the name of the C function.
func (f *zigFunction) symbol() string { return functionPrefix + f.name }

// readFunction reads what description in functions.zig writes, or what it
// writes for functions that Go cannot call. It ignores anything after that.
func readFunction(description string) (*zigFunction, error) {
	r := newDescribedReader(description)
	switch r.text() {
	case "skip":
		f := &zigFunction{name: r.text(), problem: r.text()}
		return f, r.err
	case "function":
	default:
		return nil, errDescription
	}
	f := &zigFunction{name: r.text(), types: r.text()}
	f.fails, f.out, f.optional, f.memory, f.canceled = r.bool(), r.bool(), r.bool(), r.bool(), r.bool()
	f.errors = r.names()
	described := r.parts
	f.params = make([]valueParam, r.count())
	for i := range f.params {
		f.params[i] = r.param()
	}
	f.result = r.param()
	if r.err != nil {
		return nil, r.err
	}
	// Their types' layouts must be the same too.
	f.types += "\x00" + strings.Join(described[:len(described)-len(r.parts)], "\x00")
	f.types = anonymousNumber.ReplaceAllString(f.types, "")
	if !isGoFunctionName(f.name) {
		f.problem = fmt.Sprintf("%q does not make a Go function's name; give it a name of letters, digits and underscores", f.name)
	}
	return f, nil
}

// isGoFunctionName reports whether name, from Zig, makes the name of a Go
// function.
func isGoFunctionName(name string) bool {
	goName := exportedName(name, "")
	return token.IsIdentifier(name) && token.IsIdentifier(goName) && token.IsExported(goName)
}

// addFunctions sets the function of exports that are for a pub fn, and their
// parameters' names. It moves those that Go cannot call, or that are
// different on one of the platforms, to skips.
func addFunctions(exports []export, skips []skipped, reference *image, images map[string]*image) ([]export, []skipped, error) {
	problems := map[string]string{} // By symbol.
	all := maps.Clone(reference.functionsBySymbol)
	for _, t := range builtTargets(images) {
		for symbol, f := range images[t.String()].functionsBySymbol {
			if all[symbol] == nil {
				all[symbol] = f
				problems[symbol] = fmt.Sprintf("only some platforms have it, such as %s; declare it on every platform, or use -platforms for those that have it", t)
			}
		}
	}
	for symbol, f := range all {
		if problems[symbol] == "" {
			problems[symbol] = f.problem
		}
		found := map[string]bool{}
		for _, t := range builtTargets(images) {
			other := images[t.String()].functionsBySymbol[symbol]
			switch {
			case problems[symbol] != "":
			case other == nil:
				problems[symbol] = fmt.Sprintf("it is missing on %s; declare it on every platform, or use -platforms for those that have it", t)
			case other.problem != "":
				problems[symbol] = fmt.Sprintf("on %s, %s", t, other.problem)
			case other.types != f.types || other.fails != f.fails || other.out != f.out || other.memory != f.memory:
				problems[symbol] = differentOn(t)
			default:
				f.canceled = f.canceled || other.canceled
				for _, name := range other.errors {
					found[name] = true
				}
			}
		}
		f.errors = slices.Sorted(maps.Keys(found))
	}

	var callable []export
	for _, e := range exports {
		f, ok := all[e.name]
		e.internal = e.name == freeMemory
		if !ok {
			if strings.HasPrefix(e.name, functionPrefix) {
				return nil, nil, fmt.Errorf("export fn %s: names that start with %s are for pub functions", e.name, functionPrefix)
			}
			callable = append(callable, e)
			continue
		}
		if problems[e.name] == "" {
			problems[e.name] = e.setFunction(f, reference.sourceFunctions[f.name])
		}
		if problems[e.name] == "" {
			callable = append(callable, e)
		}
	}
	slices.SortFunc(callable, func(a, b export) int { return strings.Compare(offsetSuffix(a), offsetSuffix(b)) })
	for i := range skips {
		// Found by the checks that all exports have.
		if f, ok := all[skips[i].name]; ok {
			delete(problems, skips[i].name)
			skips[i].name = f.name
		}
	}
	for symbol, problem := range problems {
		if problem != "" {
			skips = append(skips, skipped{all[symbol].name, problem})
		}
	}
	slices.SortFunc(skips, func(a, b skipped) int { return strings.Compare(a.name, b.name) })
	return callable, skips, nil
}

// setFunction makes e, the C function for f, take what only source, the pub
// function itself, has. It returns why Go cannot call it, if it cannot.
func (e *export) setFunction(f *zigFunction, source sourceFunction) (problem string) {
	e.function, e.position = f, source.position
	if len(source.parameters) == len(f.params) {
		e.parameterNames = source.parameters
	}
	malformed := "its debug info is not what zigo expects, which is a bug in zigo; please report it"
	i := 0
	next := func() *param {
		if i == len(e.params) {
			return nil
		}
		i++
		return &e.params[i-1]
	}
	for _, p := range f.params {
		if !p.passed() {
			continue
		}
		c := next()
		if c == nil {
			return malformed
		}
		if p.mode != modeDirect && p.mode != modeEnum {
			c.typ.name = "unsafe.Pointer"
		}
	}
	if f.out {
		c := next()
		if c == nil {
			return malformed
		}
		c.typ.name = "unsafe.Pointer"
		if f.result.mode == modeDirect {
			out, err := c.pointee()
			if err != nil {
				return "result: " + err.Error()
			}
			if out.kind == kindString || out.kind == kindSlice {
				return fmt.Sprintf("result: returning %s is not supported; return a []const u8 or another slice, which Go gets as its own", out.name)
			}
			e.out = &out
		}
	}
	if f.memory {
		c := next()
		if c == nil {
			return malformed
		}
		c.typ.name = "unsafe.Pointer"
	}
	if i != len(e.params) {
		return malformed
	}
	return ""
}

// pointeeType returns what the pointer type at off points to.
func pointeeType(d *dwarf.Data, off dwarf.Offset) (goType, error) {
	_, entry, err := resolveType(d, off)
	if err != nil {
		return goType{}, err
	}
	elem, ok := entry.Val(dwarf.AttrType).(dwarf.Offset)
	if entry.Tag != dwarf.TagPointerType || !ok {
		return goType{}, errors.New("its debug info is not what zigo expects, which is a bug in zigo; please report it")
	}
	return valueType(d, elem)
}

// sourceFunction is what the debug info has of a pub function itself.
type sourceFunction struct {
	// parameters are their names. It can leave out some that are not used.
	parameters []string
	position   sourcePosition
}

// sourceAddresses returns the names of the pub functions, by the address
// that a Debug build's pointer to each one has.
func (img *image) sourceAddresses() map[uint64][]string {
	functions := map[uint64][]string{}
	for symbol, addr := range img.sources {
		if pointer, ok := img.dataAt(addr, 8); ok {
			function := binary.LittleEndian.Uint64(pointer)
			functions[function] = append(functions[function], strings.TrimPrefix(symbol, sourcePrefix))
		}
	}
	return functions
}

// readSourceFunctions reads the debug info of the pub functions, and where
// types are.
func (img *image) readSourceFunctions(d *dwarf.Data, address addressFunc) error {
	functions := img.sourceAddresses()
	if len(functions) == 0 {
		return nil
	}
	if img.sourceFunctions == nil {
		img.sourceFunctions, img.typePositions = map[string]sourceFunction{}, map[string]sourcePosition{}
	}
	var unit debugUnit
	r := d.Reader()
	for {
		entry, err := r.Next()
		if err != nil || entry == nil {
			return err
		}
		if entry.Tag == dwarf.TagCompileUnit {
			unit = debugUnit{d: d, entry: entry}
		}
		switch entry.Tag {
		case dwarf.TagStructType, dwarf.TagEnumerationType:
			position, err := unit.position(entry)
			if err != nil {
				return err
			}
			if _, found := img.typePositions[position.name]; !found && position.name != "" {
				img.typePositions[position.name] = position
			}
			continue // Types declared in it are its children.
		case dwarf.TagSubprogram:
		default:
			continue
		}
		low, ok := entry.Val(dwarf.AttrLowpc).(uint64)
		if ok {
			low, ok = address(low)
		}
		if !ok || functions[low] == nil {
			r.SkipChildren()
			continue
		}
		var f sourceFunction
		if f.position, err = unit.position(entry); err != nil {
			return err
		}
		for entry.Children {
			child, err := r.Next()
			if err != nil {
				return err
			}
			if child == nil || child.Tag == 0 {
				break
			}
			if child.Children {
				r.SkipChildren()
			}
			if child.Tag != dwarf.TagFormalParameter {
				continue
			}
			if child, err = origin(d, child); err != nil {
				return err
			}
			name, _ := child.Val(dwarf.AttrName).(string)
			f.parameters = append(f.parameters, name)
		}
		for _, name := range functions[low] {
			img.sourceFunctions[name] = f
		}
	}
}

// libraryError is an error that the library's functions can return.
type libraryError struct {
	goName, name string
	doc          []string // From goComment.
}

// libraryErrors returns the errors that have a constant in Go: all those
// that the library can return, except for those of functions that return
// anyerror, and any whose names cannot be part of one. taken has the names that are already used.
func libraryErrors(exports []export, docs libraryDocs, taken map[string]bool) []libraryError {
	names := map[string]bool{}
	for _, e := range exports {
		if e.function != nil {
			for _, name := range e.function.errors {
				names[name] = true
			}
		}
		if e.rows != nil {
			for _, name := range e.rows.errors {
				names[name] = true
			}
		}
	}
	var errs []libraryError
	for _, name := range slices.Sorted(maps.Keys(names)) {
		goName := "Err" + exportedName(name, "")
		if !token.IsIdentifier(goName) {
			continue
		}
		for taken[goName] {
			goName += "_"
		}
		taken[goName] = true
		errs = append(errs, libraryError{goName, name, goComment(goName, docs.errors[name])})
	}
	return errs
}

// errorConsts declares the constants for errors, of the type called typ.
func (s *source) errorConsts(errs []libraryError, typ string) ast.Decl {
	doc := s.comment("Errors that the library's functions return. To check for one, use", "errors.Is.")
	var list []constant
	for _, e := range errs {
		list = append(list, constant{e.goName, nil, callExpr(typeExpr(typ), stringLit(e.name)), e.doc})
	}
	return s.constants(doc, list)
}

// doc is the Go function's documentation, from its comment in Zig, if any.
// errs are all of the library's errors.
func (f *zigFunction) doc(goName, comment string, errs []libraryError, usesIO bool) []string {
	errors := f.errorList(errs)
	ended := ""
	if usesIO && f.canceled {
		ended = "If it is canceled because ctx ends, it returns ctx.Err()."
	}
	lines := goComment(goName, nameFirst(comment, f.name, goName))
	if lines == nil {
		text := fmt.Sprintf("%s calls the Zig function %s.", goName, f.name)
		if errors != "" {
			text += " It can return " + errors + "."
		}
		return wrapComment(strings.TrimSpace(text + " " + ended))
	}
	var more []string
	if errors != "" {
		more = append(more, goName+" can return "+errors+".")
	}
	if ended != "" {
		more = append(more, ended)
	}
	if more != nil {
		lines = append(append(lines, ""), wrapComment(strings.Join(more, " "))...)
	}
	return lines
}

// errorList lists the errors that a function can return, if they all have
// constants, and there are not too many.
func (f *zigFunction) errorList(errs []libraryError) string {
	var names []string
	for _, e := range errs {
		if slices.Contains(f.errors, e.name) {
			names = append(names, e.goName)
		}
	}
	// Those from Zig's standard library can be long.
	const most = 8
	switch n := len(names); {
	case n == 0 || n != len(f.errors) || n > most:
		return ""
	case n == 1:
		return names[0]
	default:
		return strings.Join(names[:n-1], ", ") + " or " + names[n-1]
	}
}

// joinParams puts parameters of the same type together, as in (a, b string).
func joinParams(params []*ast.Field, types []string) []*ast.Field {
	var joined []*ast.Field
	for i, p := range params {
		if i > 0 && types[i] == types[i-1] {
			last := joined[len(joined)-1]
			last.Names = append(last.Names, p.Names...)
		} else {
			joined = append(joined, p)
		}
	}
	return joined
}
