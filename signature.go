package main

import (
	"debug/dwarf"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// export is an exported Zig function and its Go signature.
type export struct {
	name   string
	addr   uint64
	params []param
	result *goType // nil for void.
	// debugName is the name in the debug info. It is not always this name:
	// when functions have the same code, the compiler can keep one of them.
	debugName string
	zig       bool // Whether Zig compiled it, rather than a C compiler.
	// position is where it is declared. For a pub function, it is not that of
	// the C function that zigo made.
	position sourcePosition

	rows     *rowFunc     // For a stream or bulk input function, or nil.
	function *zigFunction // For a pub function, or nil.
	// out is the type of a pub function's result from the debug info, if one
	// of the C function's parameters is a pointer to it, or nil.
	out *goType
	// parameterNames are those of a pub function's own parameters, or empty
	// if they are not known.
	parameterNames []string
	internal       bool // Whether only zigo's own code calls it.
	// avoid are names its Go function's parameters must not have: those of
	// the library's private functions and types.
	avoid map[string]bool

	unsupported string // Why zigo cannot call it, if it cannot.
	// fastOn has whether each platform calls it without the scheduler
	// handoff.
	fastOn map[string]bool
	// bounded reports whether the analysis proved it bounded on every
	// platform; unboundedReason says why not, for the first where it did not.
	bounded         bool
	unboundedReason string
}

type param struct {
	name string
	typ  goType
	// pointee returns what a pointer points to.
	pointee func() (goType, error)
}

// kind is how a value crosses the call boundary.
type kind int

const (
	kindInt     kind = iota // An integer, enum or bool in one register.
	kindBool                // A bool in one register.
	kindPointer             // A pointer in one register.
	kindString              // zigo.String: pointer and length registers.
	kindSlice               // zigo.Slice(T): pointer and length registers.
	kindFloat               // A float, through an adapter. See byvalue.go.
	kindStruct              // A struct or union, through an adapter.
)

type goType struct {
	kind kind
	// name is the Go type: uint64, *uint32, unsafe.Pointer, string, []byte...
	name string
	// size in bytes, for all kinds but kindString, kindSlice and kindStruct.
	size int64
	// ctype is the layout, for kindStruct. nameTypes sets name.
	ctype *cType
	// wrapper is the layout of the struct around an integer, for kindInt, or
	// nil. See valueType.
	wrapper *cType
}

// describe formats e's Go signature, for messages.
func (e export) describe() string {
	var params []string
	for _, p := range e.params {
		params = append(params, p.name+" "+p.typ.name)
	}
	s := e.name + "(" + strings.Join(params, ", ") + ")"
	if e.result != nil {
		s += " " + e.result.name
	}
	return s
}

// fast reports whether any platform calls e without the scheduler handoff.
func (e export) fast() bool {
	return slices.Contains(slices.Collect(maps.Values(e.fastOn)), true)
}

// fastOnSome reports whether only some platforms do.
func (e export) fastOnSome() bool {
	return e.fast() && slices.Contains(slices.Collect(maps.Values(e.fastOn)), false)
}

// goName is e's name in Go. trim is removed from the front first.
func (e export) goName(trim string) string {
	if e.function != nil {
		return declName(e.function.name, trim)
	}
	return exportedName(e.zigName(), trim)
}

// zigName is e's name in Zig, which is not its symbol's if zigo exported it.
func (e export) zigName() string {
	switch {
	case e.rows != nil:
		return e.rows.name
	case e.function != nil:
		return e.function.name
	}
	return e.name
}

// fails reports whether e is a pub function that can return an error.
func (e export) fails() bool { return e.function != nil && e.function.fails }

// registers returns how many argument registers t takes.
func (t goType) registers() int {
	if t.kind == kindString || t.kind == kindSlice {
		return 2
	}
	return 1
}

// maxRegisters is the number of argument registers zigo passes. Functions
// that need more have adapters.
const maxRegisters = 6

// skipped is an exported function zigo cannot call, and why.
type skipped struct {
	name, reason string
}

// readSignatures finds each export's parameters and result in the debug
// info, matching functions by address. It adds the addresses of those it
// finds to found. If zigo does not support an export's signature, it says why
// there.
func readSignatures(d *dwarf.Data, address addressFunc, exports []export, found map[uint64]bool) error {
	// A function can be exported with several names.
	byAddr := map[uint64][]*export{}
	for i := range exports {
		byAddr[exports[i].addr] = append(byAddr[exports[i].addr], &exports[i])
	}
	zig := false
	var unit debugUnit
	r := d.Reader()
	for {
		entry, err := r.Next()
		if err != nil {
			return err
		}
		if entry == nil {
			return nil
		}
		if entry.Tag == dwarf.TagCompileUnit {
			producer, _ := entry.Val(dwarf.AttrProducer).(string)
			zig = strings.HasPrefix(producer, "zig ")
			unit = debugUnit{d: d, entry: entry}
		}
		if entry.Tag != dwarf.TagSubprogram {
			continue
		}
		low, ok := entry.Val(dwarf.AttrLowpc).(uint64)
		if ok {
			low, ok = address(low)
		}
		names := byAddr[low]
		if !ok || len(names) == 0 || found[low] {
			if entry.Children {
				r.SkipChildren()
			}
			continue
		}
		found[low] = true
		var sig export
		if err := readSignature(d, r, entry, &sig); err != nil {
			sig.unsupported = err.Error()
		}
		position, err := unit.position(entry)
		if err != nil {
			return err
		}
		for _, e := range names {
			e.position = position
			e.params, e.result = slices.Clone(sig.params), sig.result
			e.debugName, e.zig, e.unsupported = sig.debugName, zig, sig.unsupported
		}
	}
}

// skipUnsupported moves the exports whose signatures zigo does not support
// to img.skipped.
func (img *image) skipUnsupported(found map[uint64]bool) {
	supported := img.exports[:0]
	for _, e := range img.exports {
		switch {
		case !found[e.addr]:
			img.skipped = append(img.skipped, skipped{e.name, "no debug info for its signature; build it with debug info, such as with -g for C"})
		case e.unsupported != "":
			img.skipped = append(img.skipped, skipped{e.name, e.unsupported})
		default:
			supported = append(supported, e)
		}
	}
	img.exports = supported
}

// checkPlatforms skips the exports with adapters whose signatures are
// different on a platform, such as because a C header defines a struct
// differently there. Adapters rely on the layouts from one platform's Debug
// build. Optimized builds can leave out parameters, so it ignores functions
// that seem to have another number of them. They can also use the code of
// another function, with another signature, if it is the same.
func checkPlatforms(exports []export, skips []skipped, images map[string]*image) ([]export, []skipped) {
	var same []export
	for _, e := range exports {
		reason := ""
		for _, t := range builtTargets(images) {
			if reason != "" {
				break
			}
			// This does not depend on that platform's debug info, which can
			// have another name for the function.
			if t.String() == darwinARM64.String() && e.unclearStruct() {
				reason = fmt.Sprintf("on %s, it has a packed struct, or an extern struct of one integer called bits, "+
					"which are passed differently there, but zigo cannot tell which it is; pass a pointer to it", t)
				break
			}
			other, ok := images[t.String()].signatures[e.name]
			if e.adapter() == noAdapter || !ok || other.debugName != e.name {
				continue
			}
			switch {
			case other.unsupported != "":
				reason = fmt.Sprintf("on %s, %s", t, other.unsupported)
			case len(other.params) == len(e.params) && (other.result == nil) == (e.result == nil) && other.shape() != e.shape():
				reason = differentOn(t)
			}
		}
		if reason != "" {
			skips = append(skips, skipped{e.name, reason})
		} else {
			same = append(same, e)
		}
	}
	slices.SortFunc(skips, func(a, b skipped) int { return strings.Compare(a.name, b.name) })
	return same, skips
}

// origin returns the entry with entry's name and type. If the compiler also
// inlined a function, those of the function and its parameters are shared by
// all its copies, in other entries.
func origin(d *dwarf.Data, entry *dwarf.Entry) (*dwarf.Entry, error) {
	for range maxByValueNesting {
		off, ok := entry.Val(dwarf.AttrAbstractOrigin).(dwarf.Offset)
		if !ok {
			return entry, nil
		}
		r := d.Reader()
		r.Seek(off)
		next, err := r.Next()
		if err != nil {
			return nil, err
		}
		if next == nil {
			break
		}
		entry = next
	}
	return nil, errors.New("its debug info is not what zigo expects, which is a bug in zigo; please report it")
}

func readSignature(d *dwarf.Data, r *dwarf.Reader, entry *dwarf.Entry, e *export) error {
	children := entry.Children
	entry, err := origin(d, entry)
	if err != nil {
		return err
	}
	e.debugName, _ = entry.Val(dwarf.AttrName).(string)
	if off, ok := entry.Val(dwarf.AttrType).(dwarf.Offset); ok {
		t, err := d.Type(off)
		if err != nil {
			return err
		}
		if _, void := t.(*dwarf.VoidType); !void && t.Size() != 0 {
			gt, err := valueType(d, off)
			if err != nil {
				return fmt.Errorf("result: %w", err)
			}
			if gt.kind == kindString || gt.kind == kindSlice {
				return fmt.Errorf("result: returning %s is not supported; fill a zigo.Slice parameter instead", gt.name)
			}
			e.result = &gt
		}
	}
	if !children {
		return nil
	}
	for {
		child, err := r.Next()
		if err != nil {
			return err
		}
		if child == nil || child.Tag == 0 {
			break
		}
		if child.Tag != dwarf.TagFormalParameter {
			if child.Children {
				r.SkipChildren()
			}
			continue
		}
		if child, err = origin(d, child); err != nil {
			return err
		}
		name, _ := child.Val(dwarf.AttrName).(string)
		off, ok := child.Val(dwarf.AttrType).(dwarf.Offset)
		if !ok {
			return fmt.Errorf("parameter %s: no type in debug info; build it with debug info, such as with -g for C", name)
		}
		gt, err := valueType(d, off)
		if err != nil {
			return fmt.Errorf("parameter %s: %w", name, err)
		}
		pointee := func() (goType, error) { return pointeeType(d, off) }
		e.params = append(e.params, param{name: name, typ: gt, pointee: pointee})
	}
	return nil
}

// mapType maps a scalar Zig type to how it crosses to Go. valueType also
// handles structs.
func mapType(t dwarf.Type) (goType, error) {
	switch t := t.(type) {
	case *dwarf.BoolType:
		return goType{kind: kindBool, name: "bool", size: 1}, nil
	case *dwarf.UintType:
		return intType(t.Name, t.ByteSize, false)
	case *dwarf.IntType:
		return intType(t.Name, t.ByteSize, true)
	case *dwarf.EnumType:
		// C enums, such as error codes, often have negative values.
		signed := false
		for _, v := range t.Val {
			signed = signed || v.Val < 0
		}
		return intType(t.EnumName, t.ByteSize, signed)
	case *dwarf.CharType:
		return intType(t.Name, t.ByteSize, true)
	case *dwarf.UcharType:
		return intType(t.Name, t.ByteSize, false)
	case *dwarf.PtrType:
		if elem, ok := elemType(t.Type); ok {
			return goType{kind: kindPointer, name: "*" + elem, size: 8}, nil
		}
		return goType{kind: kindPointer, name: "unsafe.Pointer", size: 8}, nil
	case *dwarf.TypedefType:
		// A C typedef, such as int64_t, or how Zig names optional pointers,
		// ?*T.
		gt, err := mapType(t.Type)
		if err != nil {
			return goType{}, fmt.Errorf("type %s: %w", t.Name, err)
		}
		return gt, nil
	case *dwarf.QualType:
		return mapType(t.Type) // const or volatile.
	case *dwarf.FloatType:
		if t.ByteSize == 4 || t.ByteSize == 8 {
			return goType{kind: kindFloat, name: fmt.Sprintf("float%d", 8*t.ByteSize), size: t.ByteSize}, nil
		}
		return goType{}, fmt.Errorf("floating-point %s of %d bytes is not supported; pass it through a pointer", t.Name, t.ByteSize)
	}
	return goType{}, fmt.Errorf("type %s is not supported; pass a pointer", t)
}

// differentOn is why zigo skips a function whose parameters or result are
// different on t.
func differentOn(t target) string {
	return fmt.Sprintf("its parameters or result are different on %s; use types of the same size on every platform, "+
		"such as u32 rather than c_long, or -platforms for those that have the same", t)
}

func intType(name string, size int64, signed bool) (goType, error) {
	if size != 1 && size != 2 && size != 4 && size != 8 {
		return goType{}, fmt.Errorf("integer type %s of %d bytes is not supported; use an integer of 8, 16, 32 or 64 bits", name, size)
	}
	switch {
	case name == "usize":
		return goType{kind: kindInt, name: "uint", size: size}, nil
	case name == "isize":
		return goType{kind: kindInt, name: "int", size: size}, nil
	case signed:
		return goType{kind: kindInt, name: fmt.Sprintf("int%d", 8*size), size: size}, nil
	}
	return goType{kind: kindInt, name: fmt.Sprintf("uint%d", 8*size), size: size}, nil
}

// elemType returns the Go type for elements a pointer points to, when it is
// a plain integer, bool or float.
func elemType(t dwarf.Type) (string, bool) {
	switch t := t.(type) {
	case *dwarf.BoolType:
		return "bool", true
	case *dwarf.UintType, *dwarf.IntType:
		gt, err := mapType(t)
		return gt.name, err == nil
	case *dwarf.TypedefType:
		return elemType(t.Type)
	case *dwarf.FloatType:
		switch t.ByteSize {
		case 4:
			return "float32", true
		case 8:
			return "float64", true
		}
	}
	return "", false
}

// isZigoSlice reports whether t is zigo.String or a zigo.Slice(T).
func isZigoSlice(t *dwarf.StructType) bool {
	name, ok := strings.CutPrefix(t.StructName, "zigo.")
	return ok && (name == "String" || strings.HasPrefix(name, "Slice("))
}

// sliceType maps zigo.String and zigo.Slice(T): extern structs of a pointer
// and a usize length, passed in two registers.
func sliceType(t *dwarf.StructType) (goType, error) {
	name := strings.TrimPrefix(t.StructName, "zigo.")
	isString := name == "String"
	if len(t.Field) != 2 || t.Field[0].Name != "ptr" || t.Field[1].Name != "len" || t.ByteSize != 16 {
		return goType{}, fmt.Errorf("struct %s is not zigo's %s", t.StructName, name)
	}
	if isString {
		return goType{kind: kindString, name: "string"}, nil
	}
	p, ok := t.Field[0].Type.(*dwarf.PtrType)
	if !ok {
		return goType{}, fmt.Errorf("struct %s is not zigo's Slice", t.StructName)
	}
	elem, ok := elemType(p.Type)
	if !ok {
		return goType{}, fmt.Errorf("%s: only slices of integers, bools and floats are supported", t.StructName)
	}
	if elem == "uint8" {
		elem = "byte"
	}
	return goType{kind: kindSlice, name: "[]" + elem}, nil
}
