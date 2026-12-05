package main

import (
	"cmp"
	"debug/dwarf"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// zigo's calls pass up to 6 integer registers, and return one. Functions that
// need anything else, such as floats, structs or more parameters, get an
// adapter: a function that takes what zigo can pass, and calls them. So a
// compiler applies each platform's rules for where values go, rather than
// zigo.
//
// It must be the compiler that built the function. They do not always agree:
// on arm64, Clang passes a struct with an array of 4 floats in 4 float
// registers, as the rules say, but Zig 0.17 passes it in 2 integer ones. So
// Zig functions have adapters in Zig, and others have them in C.
//
// If the values fit in registers, an adapter takes them there, with floats
// as their bits. Otherwise, it takes the address of a block, a struct of the
// parameters and then the result.

// adapterPrefix starts adapters' names, before their functions' names.
const adapterPrefix = "zigo_adapt_"

// cType is the layout of a type that is passed by value, or is part of one.
type cType struct {
	kind   cKind
	scalar goType // For cScalar.
	// elem is what's in a cArray, with count, or a cSlice, or what a cOptional
	// points to, or the struct that a cOuter is.
	elem  *cType
	count int64
	// For cStruct, cUnion and cEnum: the name in the debug info, the Go type's name,
	// which nameTypes sets, and the fields.
	name, goName string
	fields       []cField
	values       []enumValue // For cEnum, with scalar.

	size, align int64
}

// enumValue is one of an enum's values. nameTypes sets its name in Go, if it
// can have one.
type enumValue struct{ name, value, goName string }

type cKind int

const (
	cScalar cKind = iota
	cArray
	cStruct
	cUnion
	// The rest are only in Go's own types, for pub functions. See values.go.
	cEnum
	cSlice
	cOptional // A pointer, or nil.
	cOuter    // A struct that this is in.
)

type cField struct {
	name   string
	typ    *cType
	offset int64
}

// shape describes a type's layout. Two types with the same shape are passed
// in the same way.
func (t *cType) shape() string {
	switch t.kind {
	case cScalar:
		return t.scalar.name
	case cArray:
		return fmt.Sprintf("[%d]%s", t.count, t.elem.shape())
	case cSlice:
		return "[]" + t.elem.shape()
	case cOptional:
		return "*" + t.elem.shape()
	case cOuter:
		return t.name
	case cEnum:
		return fmt.Sprintf("enum %s %v", t.scalar.name, t.values)
	}
	var fields []string
	for _, f := range t.fields {
		fields = append(fields, f.name+" "+f.typ.shape())
	}
	keyword := "struct"
	if t.kind == cUnion {
		keyword = "union"
	}
	return keyword + "{" + strings.Join(fields, "; ") + "}"
}

// hasPointer reports whether t contains a pointer.
func (t *cType) hasPointer() bool {
	switch t.kind {
	case cScalar:
		return t.scalar.kind == kindPointer || t.scalar.kind == kindString
	case cArray:
		return t.elem.hasPointer()
	case cSlice, cOptional, cOuter:
		return true
	case cEnum:
		return false
	}
	return slices.ContainsFunc(t.fields, func(f cField) bool { return f.typ.hasPointer() })
}

// DWARF attributes and values debug/dwarf does not name.
const (
	attrAlignment     dwarf.Attr = 0x88
	attrGNUVector     dwarf.Attr = 0x2107
	passByReference              = 4 // DW_CC_pass_by_reference, for DW_AT_calling_convention.
	maxByValue                   = 1 << 16
	maxByValueNesting            = 32
)

var errVaList = errors.New("a C va_list, which Go cannot make; use a function that takes its values another way")

// valueType returns how a parameter or result of the type at off crosses to
// Go.
func valueType(d *dwarf.Data, off dwarf.Offset) (goType, error) {
	typ, entry, err := resolveType(d, off)
	if err != nil {
		return goType{}, err
	}
	if entry.Tag == dwarf.TagStructType || entry.Tag == dwarf.TagUnionType {
		if s, ok := typ.(*dwarf.StructType); ok && isZigoSlice(s) {
			return sliceType(s)
		}
		t, err := readCType(d, off, 0)
		if err != nil {
			return goType{}, err
		}
		// A struct of one integer is passed in a register as the integer is.
		// Not always on the stack: for macOS on arm64, it takes up 8 bytes
		// there, but an integer takes up its size. So adapters need to know
		// that it is a struct. Zig's packed structs look like this too, with
		// a field called bits, but are always passed as integers.
		if t.kind == cStruct && len(t.fields) == 1 && t.fields[0].typ.kind == cScalar && t.fields[0].typ.scalar.kind == kindInt {
			scalar := t.fields[0].typ.scalar
			scalar.wrapper = t
			return scalar, nil
		}
		return goType{kind: kindStruct, ctype: t}, nil
	}
	return mapType(typ)
}

// resolveType returns the type at off, and its entry, without any typedefs
// or qualifiers.
func resolveType(d *dwarf.Data, off dwarf.Offset) (dwarf.Type, *dwarf.Entry, error) {
	for range maxByValueNesting {
		r := d.Reader()
		r.Seek(off)
		entry, err := r.Next()
		if err != nil {
			return nil, nil, err
		}
		if entry == nil {
			break
		}
		name, _ := entry.Val(dwarf.AttrName).(string)
		switch name {
		case "va_list", "__va_list", "__builtin_va_list", "__gnuc_va_list", "__va_list_tag":
			return nil, nil, errVaList
		}
		switch entry.Tag {
		case dwarf.TagTypedef, dwarf.TagConstType, dwarf.TagVolatileType:
			if align, ok := entry.Val(attrAlignment).(int64); ok && entry.Tag == dwarf.TagTypedef {
				return nil, nil, fmt.Errorf("type %s is aligned to %d bytes, which is not supported; pass a pointer to it", name, align)
			}
			next, ok := entry.Val(dwarf.AttrType).(dwarf.Offset)
			if !ok {
				return nil, nil, fmt.Errorf("type %s is not supported; pass a pointer to it", name)
			}
			off = next
			continue
		}
		t, err := d.Type(off)
		return t, entry, err
	}
	return nil, nil, errors.New("its type has too many typedefs; pass a pointer to it")
}

// readCType reads the layout of the type at off. C's rules for passing a
// struct depend on all of its fields, so it returns an error for anything
// that the adapters could not reproduce.
func readCType(d *dwarf.Data, off dwarf.Offset, depth int) (*cType, error) {
	if depth > maxByValueNesting {
		return nil, errors.New("its type is nested too deeply; pass a pointer to it")
	}
	typ, entry, err := resolveType(d, off)
	if err != nil {
		return nil, err
	}
	switch entry.Tag {
	case dwarf.TagArrayType:
		return readArray(d, entry, depth)
	case dwarf.TagStructType, dwarf.TagUnionType:
	default:
		gt, err := mapType(typ)
		if err != nil {
			return nil, err
		}
		if gt.kind == kindPointer {
			gt.name = "unsafe.Pointer"
		}
		t := &cType{scalar: gt, size: gt.size, align: gt.size}
		return t, checkAlignment(entry, t, "type "+gt.name)
	}

	t := &cType{kind: cStruct, align: 1}
	if entry.Tag == dwarf.TagUnionType {
		t.kind = cUnion
	}
	t.name = typeName(d, off)
	describe := fmt.Sprintf("struct %s by value", t.name)
	if t.kind == cUnion {
		describe = fmt.Sprintf("union %s by value", t.name)
	}
	unsupported := func(format string, args ...any) error {
		err := fmt.Errorf("%s: %s", describe, fmt.Sprintf(format, args...))
		if depth == 0 {
			err = fmt.Errorf("%w; pass a pointer", err)
		}
		return err
	}
	if cc, ok := entry.Val(dwarf.AttrCalling).(int64); ok && cc == passByReference {
		return nil, unsupported("C++ passes it by reference")
	}
	declared, ok := entry.Val(dwarf.AttrByteSize).(int64)
	if !ok || declared == 0 || declared > maxByValue {
		return nil, unsupported("its size is not supported")
	}
	if !entry.Children {
		return nil, unsupported("it has no fields")
	}
	r := d.Reader()
	r.Seek(entry.Offset)
	if _, err := r.Next(); err != nil {
		return nil, err
	}
	for {
		child, err := r.Next()
		if err != nil {
			return nil, err
		}
		if child == nil || child.Tag == 0 {
			break
		}
		if child.Children {
			r.SkipChildren()
		}
		switch child.Tag {
		case dwarf.TagMember:
		case dwarf.TagInheritance, dwarf.TagVariantPart:
			return nil, unsupported("it has parts other than fields")
		default:
			continue // Types and functions declared in it.
		}
		name, _ := child.Val(dwarf.AttrName).(string)
		if child.Val(dwarf.AttrBitSize) != nil || child.Val(dwarf.AttrDataBitOffset) != nil {
			return nil, unsupported("its field %s is a bit-field", name)
		}
		if child.Val(dwarf.AttrExternal) != nil {
			continue // A C++ static member.
		}
		fieldOff, ok := child.Val(dwarf.AttrType).(dwarf.Offset)
		if !ok {
			return nil, unsupported("its field %s has no type", name)
		}
		if _, e, err := resolveType(d, fieldOff); err == nil && e.Tag == dwarf.TagBaseType {
			if size, ok := e.Val(dwarf.AttrByteSize).(int64); ok && size == 0 {
				continue // Zig's void, which takes no space.
			}
		}
		ft, err := readCType(d, fieldOff, depth+1)
		if err != nil {
			return nil, unsupported("its field %s: %v", name, err)
		}
		if err := checkAlignment(child, ft, "its field "+name); err != nil {
			return nil, unsupported("%v", err)
		}
		if t.kind == cUnion && ft.hasPointer() {
			return nil, unsupported("Go's garbage collector would not see the pointer in its field %s", name)
		}
		at := int64(0)
		if t.kind == cStruct {
			at = roundUp(t.size, ft.align)
		}
		where, ok := child.Val(dwarf.AttrDataMemberLoc).(int64)
		if !ok && child.Val(dwarf.AttrDataMemberLoc) != nil {
			return nil, unsupported("its field %s has no fixed place", name)
		}
		if where != at {
			return nil, unsupported("its field %s is at byte %d, rather than %d as in a normal C struct", name, where, at)
		}
		t.fields = append(t.fields, cField{name: name, typ: ft, offset: at})
		t.size = max(t.size, at+ft.size)
		t.align = max(t.align, ft.align)
	}
	if len(t.fields) == 0 {
		return nil, unsupported("it has no fields")
	}
	t.size = roundUp(t.size, t.align)
	if t.size != declared {
		return nil, unsupported("it takes %d bytes, rather than %d as a normal C struct would", declared, t.size)
	}
	if err := checkAlignment(entry, t, "it"); err != nil {
		return nil, unsupported("%v", err)
	}
	return t, nil
}

func readArray(d *dwarf.Data, entry *dwarf.Entry, depth int) (*cType, error) {
	if entry.Val(attrGNUVector) != nil {
		return nil, errors.New("SIMD vectors are not supported")
	}
	elemOff, ok := entry.Val(dwarf.AttrType).(dwarf.Offset)
	if !ok || !entry.Children {
		return nil, errors.New("an array without a type or length")
	}
	t, err := readCType(d, elemOff, depth+1)
	if err != nil {
		return nil, err
	}
	var counts []int64
	r := d.Reader()
	r.Seek(entry.Offset)
	if _, err := r.Next(); err != nil {
		return nil, err
	}
	for {
		child, err := r.Next()
		if err != nil {
			return nil, err
		}
		if child == nil || child.Tag == 0 {
			break
		}
		if child.Tag != dwarf.TagSubrangeType {
			return nil, errors.New("an array without a fixed length")
		}
		count, ok := child.Val(dwarf.AttrCount).(int64)
		if !ok {
			upper, hasUpper := child.Val(dwarf.AttrUpperBound).(int64)
			if count = upper + 1; !hasUpper {
				count = 0
			}
		}
		if count <= 0 || count > maxByValue {
			return nil, errors.New("an array without a fixed length of 1 or more")
		}
		counts = append(counts, count)
	}
	// The last dimension's elements are next to each other.
	for _, count := range slices.Backward(counts) {
		t = &cType{kind: cArray, elem: t, count: count, size: t.size * count, align: t.align}
		if t.size > maxByValue {
			return nil, errors.New("its size is not supported")
		}
	}
	if len(counts) == 0 {
		return nil, errors.New("an array without a length")
	}
	return t, nil
}

// checkAlignment returns an error if entry says that what it describes, of
// type t, has another alignment than usual. That can change how a struct is
// passed even if its fields stay in the same places.
func checkAlignment(entry *dwarf.Entry, t *cType, what string) error {
	if align, ok := entry.Val(attrAlignment).(int64); ok && align != 0 && align != t.align {
		return fmt.Errorf("%s is aligned to %d bytes, rather than %d", what, align, t.align)
	}
	return nil
}

// typeName returns the name of the type at off: its typedef's, if it has
// one, as C's unnamed structs often do.
func typeName(d *dwarf.Data, off dwarf.Offset) string {
	for range maxByValueNesting {
		r := d.Reader()
		r.Seek(off)
		entry, err := r.Next()
		if err != nil || entry == nil {
			return ""
		}
		if name, ok := entry.Val(dwarf.AttrName).(string); ok && entry.Tag != dwarf.TagConstType && entry.Tag != dwarf.TagVolatileType {
			return name
		}
		next, ok := entry.Val(dwarf.AttrType).(dwarf.Offset)
		if !ok {
			return ""
		}
		off = next
	}
	return ""
}

func roundUp(n, align int64) int64 { return (n + align - 1) / align * align }

// adapter is how zigo calls an export, if not directly.
type adapter int

const (
	noAdapter       adapter = iota
	registerAdapter         // Takes values in registers, with floats as bits.
	blockAdapter            // Takes the address of a block.
)

// adapter returns how zigo calls e.
func (e export) adapter() adapter {
	registers, floats, structs := 0, false, false
	see := func(t goType) {
		floats = floats || t.kind == kindFloat
		structs = structs || t.kind == kindStruct
	}
	for _, p := range e.params {
		registers += p.typ.registers()
		see(p.typ)
	}
	if e.result != nil {
		see(*e.result)
	}
	switch {
	case structs || registers > maxRegisters:
		return blockAdapter
	case floats:
		return registerAdapter
	}
	return noAdapter
}

// symbol returns the name of the function to call for e.
func (e export) symbol() string {
	if e.adapter() != noAdapter {
		return adapterPrefix + e.name
	}
	return e.name
}

// shape describes how e's parameters and result are passed. It does not
// include parameters' names.
func (e export) shape() string {
	var params []string
	for _, p := range e.params {
		params = append(params, p.typ.shape())
	}
	s := "(" + strings.Join(params, ", ") + ")"
	if e.result != nil {
		s += " " + e.result.shape()
	}
	return s
}

func (t goType) shape() string {
	if t.ctype != nil {
		return t.ctype.shape()
	}
	return t.name
}

// looksPacked reports whether t can be a Zig packed struct.
func (t goType) looksPacked() bool {
	return t.wrapper != nil && t.wrapper.fields[0].name == "bits" && strings.HasPrefix(t.name, "uint")
}

// layout returns the layout of t, one of e's parameters or its result, as
// the function's own code has it.
func (e export) layout(t goType) *cType {
	if t.wrapper != nil && !(e.zig && t.looksPacked()) {
		return t.wrapper
	}
	return t.layout()
}

// unclearStruct reports whether a parameter can be a Zig packed struct or
// another struct of one integer, and it can be on the stack, where macOS on
// arm64 passes them differently.
func (e export) unclearStruct() bool {
	if !e.zig {
		return false
	}
	// The most integer registers the parameters can take.
	registers, unclear := 0, false
	for _, p := range e.params {
		registers += int((p.typ.layout().size + 7) / 8)
		unclear = unclear || p.typ.looksPacked() && p.typ.size < 8
	}
	return unclear && registers > 8
}

// layout returns t's layout in memory.
func (t goType) layout() *cType {
	switch t.kind {
	case kindStruct:
		return t.ctype
	case kindString, kindSlice:
		pointer := &cType{scalar: goType{kind: kindPointer, name: "unsafe.Pointer", size: 8}, size: 8, align: 8}
		length := &cType{scalar: goType{kind: kindInt, name: "uint", size: 8}, size: 8, align: 8}
		return &cType{kind: cStruct, size: 16, align: 8, fields: []cField{
			{name: "ptr", typ: pointer}, {name: "len", typ: length, offset: 8},
		}}
	case kindPointer:
		t.name = "unsafe.Pointer"
	}
	return &cType{scalar: t, size: t.size, align: t.size}
}

// adapterSources returns the source of the adapters that exports need, in C
// and in Zig. Either is "" if it would have none.
func adapterSources(exports []export) (cSource, zigSource string) {
	c, z := newAdapterWriter(false), newAdapterWriter(true)
	for i, e := range exports {
		switch {
		case e.adapter() == noAdapter:
		case e.zig:
			z.adapter(e, i)
		default:
			c.adapter(e, i)
		}
	}
	return c.source(), z.source()
}

// adapterWriter writes adapters in one language.
type adapterWriter struct {
	zig   bool
	types map[string]string // Their names, by shape.
	out   strings.Builder
}

func newAdapterWriter(zig bool) *adapterWriter {
	return &adapterWriter{zig: zig, types: map[string]string{}}
}

func (w *adapterWriter) source() string {
	if w.out.Len() == 0 {
		return ""
	}
	source := "// Generated by zigo: see byvalue.go.\n"
	if w.zig {
		source += "pub const panic = @import(\"std\").debug.no_panic;\n"
	} else {
		// What macOS's names for C functions start with.
		source += "#ifdef __APPLE__\n#define PREFIX \"_\"\n#else\n#define PREFIX \"\"\n#endif\n"
	}
	return source + w.out.String()
}

func (w *adapterWriter) printf(format string, args ...any) { fmt.Fprintf(&w.out, format, args...) }

// scalar returns the name of a scalar type.
func (w *adapterWriter) scalar(t goType) string {
	switch t.kind {
	case kindBool:
		if w.zig {
			return "bool"
		}
		return "_Bool"
	case kindPointer:
		if w.zig {
			return "?*anyopaque"
		}
		return "void *"
	case kindFloat:
		if w.zig {
			return fmt.Sprintf("f%d", 8*t.size)
		}
		return map[int64]string{4: "float", 8: "double"}[t.size]
	}
	unsigned := strings.HasPrefix(t.name, "u")
	if w.zig {
		if unsigned {
			return fmt.Sprintf("u%d", 8*t.size)
		}
		return fmt.Sprintf("i%d", 8*t.size)
	}
	c := map[int64]string{1: "char", 2: "short", 4: "int", 8: "long"}[t.size]
	if unsigned {
		return "unsigned " + c
	}
	return "signed " + c
}

// field declares a field.
func (w *adapterWriter) field(name string, t *cType) string {
	dimensions := ""
	for t.kind == cArray {
		dimensions += fmt.Sprintf("[%d]", t.count)
		t = t.elem
	}
	if w.zig {
		return fmt.Sprintf("    %s: %s%s,\n", name, dimensions, w.typeName(t))
	}
	return fmt.Sprintf("\t%s %s%s;\n", w.typeName(t), name, dimensions)
}

// typeName returns the name of t, which is not an array, after declaring it
// if needed. Its assertions check zigo's idea of the layout.
func (w *adapterWriter) typeName(t *cType) string {
	if t.kind == cScalar {
		return w.scalar(t.scalar)
	}
	if name, ok := w.types[t.shape()]; ok {
		return name
	}
	var fields strings.Builder
	for i, f := range t.fields {
		fields.WriteString(w.field(fmt.Sprintf("f%d", i), f.typ))
	}
	name := "zigo_t" + strconv.Itoa(len(w.types)) // After its fields' types have theirs.
	w.types[t.shape()] = name
	keyword := "struct"
	if t.kind == cUnion {
		keyword = "union"
	}
	if !w.zig {
		w.printf("\ntypedef %s {\n%s} %s;\n", keyword, fields.String(), name)
		w.printf("_Static_assert(sizeof(%s) == %d && _Alignof(%s) == %d, \"\");\n", name, t.size, name, t.align)
		for i, f := range t.fields {
			w.printf("_Static_assert(__builtin_offsetof(%s, f%d) == %d, \"\");\n", name, i, f.offset)
		}
		return name
	}
	w.printf("\nconst %s = extern %s {\n%s};\ncomptime {\n", name, keyword, fields.String())
	w.printf("    if (@sizeOf(%s) != %d or @alignOf(%s) != %d) @compileError(\"layout\");\n", name, t.size, name, t.align)
	if t.kind == cStruct {
		for i, f := range t.fields {
			w.printf("    if (@offsetOf(%s, \"f%d\") != %d) @compileError(\"layout\");\n", name, i, f.offset)
		}
	}
	w.printf("}\n")
	return name
}

// adapter writes e's adapter. Its types and the block's have names with i,
// which is different for each export.
func (w *adapterWriter) adapter(e export, i int) {
	result := "void"
	if e.result != nil {
		result = w.typeName(e.layout(*e.result))
	}
	var types []string
	for _, p := range e.params {
		types = append(types, w.typeName(e.layout(p.typ)))
	}
	// The function's name cannot clash with anything here: C gives it
	// another, since the compiler knows some functions by name.
	function, adapter := fmt.Sprintf("zigo_f%d", i), adapterPrefix+e.name
	if w.zig {
		w.printf("\nconst %s = @extern(*const fn (%s) callconv(.c) %s, .{ .name = %s });\n",
			function, strings.Join(types, ", "), result, strconv.Quote(e.name))
		adapter = "@" + strconv.Quote(adapter)
	} else {
		w.printf("\nextern %s %s(%s) __asm__(PREFIX %s);\n",
			result, function, cmp.Or(strings.Join(types, ", "), "void"), strconv.Quote(e.name))
	}
	if e.adapter() == blockAdapter {
		w.blockAdapter(e, types, function, adapter, result, i)
	} else {
		w.registerAdapter(e, types, function, adapter, result)
	}
}

// blockAdapter writes an adapter that takes a block. blockWrapper makes a Go
// struct with the same fields.
func (w *adapterWriter) blockAdapter(e export, types []string, function, adapter, result string, i int) {
	var args []string
	var fields strings.Builder
	for j, p := range e.params {
		name := fmt.Sprintf("a%d", j)
		fields.WriteString(w.field(name, e.layout(p.typ)))
		args = append(args, "b->"+name)
	}
	call := fmt.Sprintf("%s(%s)", function, strings.Join(args, ", "))
	if e.result != nil {
		fields.WriteString(w.field("r", e.layout(*e.result)))
		call = "b->r = " + call
	}
	if w.zig {
		w.printf("const zigo_block%d = extern struct {\n%s};\n", i, fields.String())
		w.printf("export fn %s(b: *zigo_block%d) void {\n    %s;\n}\n", adapter, i, strings.ReplaceAll(call, "->", "."))
		return
	}
	w.printf("struct zigo_block%d {\n%s};\n", i, fields.String())
	w.printf("void %s(struct zigo_block%d *b)\n{\n\t%s;\n}\n", adapter, i, call)
}

// registerAdapter writes an adapter that takes values in registers. All of
// them are scalars, or zigo.String and zigo.Slice, which take two.
func (w *adapterWriter) registerAdapter(e export, types []string, function, adapter, result string) {
	var params, args []string
	var body strings.Builder
	param := func(name string) {
		if w.zig {
			params = append(params, name+": u64")
		} else {
			params = append(params, "unsigned long "+name)
		}
	}
	for j, p := range e.params {
		v, a, b := fmt.Sprintf("p%d", j), fmt.Sprintf("a%d", j), fmt.Sprintf("b%d", j)
		args = append(args, v)
		param(a)
		if p.typ.registers() == 2 {
			param(b)
			if w.zig {
				fmt.Fprintf(&body, "    const %s: %s = .{ .f0 = @ptrFromInt(%s), .f1 = %s };\n", v, types[j], a, b)
			} else {
				fmt.Fprintf(&body, "\t%s %s = {(void *)%s, %s};\n", types[j], v, a, b)
			}
			continue
		}
		if !w.zig {
			fmt.Fprintf(&body, "\t%s %s;\n\t__builtin_memcpy(&%s, &%s, sizeof %s);\n", types[j], v, v, a, v)
			continue
		}
		value := ""
		switch p.typ.kind {
		case kindBool:
			value = fmt.Sprintf("@as(u8, @truncate(%s)) != 0", a)
		case kindPointer:
			value = fmt.Sprintf("@ptrFromInt(%s)", a)
		default:
			value = fmt.Sprintf("@bitCast(@as(u%d, @truncate(%s)))", 8*p.typ.size, a)
			if e.layout(p.typ).kind == cStruct {
				value = ".{ .f0 = " + value + " }"
			}
		}
		fmt.Fprintf(&body, "    const %s: %s = %s;\n", v, types[j], value)
	}
	call := fmt.Sprintf("%s(%s)", function, strings.Join(args, ", "))
	if !w.zig {
		w.printf("unsigned long %s(%s)\n{\n%s\tunsigned long r = 0;\n", adapter, cmp.Or(strings.Join(params, ", "), "void"), body.String())
		if e.result == nil {
			w.printf("\t%s;\n", call)
		} else {
			w.printf("\t%s v = %s;\n\t__builtin_memcpy(&r, &v, sizeof v);\n", result, call)
		}
		w.printf("\treturn r;\n}\n")
		return
	}
	w.printf("export fn %s(%s) u64 {\n%s", adapter, strings.Join(params, ", "), body.String())
	switch {
	case e.result == nil:
		w.printf("    %s;\n    return 0;\n}\n", call)
	case e.result.kind == kindBool:
		w.printf("    return @intFromBool(%s);\n}\n", call)
	case e.result.kind == kindPointer:
		w.printf("    return @intFromPtr(%s);\n}\n", call)
	default:
		if e.layout(*e.result).kind == cStruct {
			call += ".f0"
		}
		w.printf("    return @as(u%d, @bitCast(%s));\n}\n", 8*e.result.size, call)
	}
}

// goExpr returns the Go type for t. nameTypes must have named its structs.
func (t *cType) goExpr() string {
	switch t.kind {
	case cScalar:
		return t.scalar.name
	case cArray:
		return fmt.Sprintf("[%d]%s", t.count, t.elem.goExpr())
	case cSlice:
		if t.elem.goExpr() == "uint8" {
			return "[]byte"
		}
		return "[]" + t.elem.goExpr()
	case cOptional:
		return "*" + t.elem.goExpr()
	case cOuter:
		return t.elem.goName
	}
	return t.goName
}

// unionStorage returns the Go type of a union's memory. It has no pointers.
func (t *cType) unionStorage() string {
	return fmt.Sprintf("[%d]uint%d", t.size/t.align, 8*t.align)
}

// goFields returns a struct's or union's fields' Go names. They are
// exported, so other packages can use them. A union's are for methods, and
// those that start with "_", such as padding, have none, and are "".
func (t *cType) goFields() []string {
	seen := map[string]bool{}
	var names []string
	for i, f := range t.fields {
		if t.kind == cUnion && strings.HasPrefix(f.name, "_") {
			names = append(names, "")
			continue
		}
		name := exportedName(f.name, "")
		if f.name == "" || !token.IsIdentifier(name) || !token.IsExported(name) || seen[name] {
			name = "Field" + strconv.Itoa(i)
		}
		for seen[name] {
			name += "_"
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

// takenNames returns the Go names that types and errors cannot have.
func takenNames(exports []export, trim string) map[string]bool {
	taken := map[string]bool{panicType: true}
	for _, e := range exports {
		if e.internal {
			continue
		}
		taken[e.goName(trim)] = true
		if e.rows != nil || e.fails() {
			taken[errorType] = true
		}
	}
	return taken
}

// key identifies a type with a name in Go. A type's shape can depend on
// which type it was found in, if they refer to each other, so this only has
// the names of those in it, if they have them.
func (t *cType) key() string {
	var inner func(t *cType) string
	inner = func(t *cType) string {
		switch t.kind {
		case cArray:
			return fmt.Sprintf("[%d]%s", t.count, inner(t.elem))
		case cSlice:
			return "[]" + inner(t.elem)
		case cOptional:
			return "*" + inner(t.elem)
		case cStruct, cUnion, cEnum:
			if t.name != "" {
				return t.name
			}
		}
		return t.shape()
	}
	if t.kind == cEnum {
		return t.name + " " + t.shape()
	}
	var key strings.Builder
	fmt.Fprintf(&key, "%s %d", t.name, t.kind)
	for _, f := range t.fields {
		key.WriteString("; ")
		key.WriteString(f.name)
		key.WriteString(" ")
		key.WriteString(inner(f.typ))
	}
	return key.String()
}

// nameTypes gives the structs and unions that exports pass by value, those
// in them, and the rows of streams and bulk input, Go names, and returns one
// of each.
//
// If the library's own file has a public name for a type, in chosen, that is
// its name. Otherwise, its name is the last part of its Zig or C name, after
// as many of the parts before it as it takes to have at least 2 letters and
// be unique. Zig's names for types without one can change between builds, so
// those get the name of the first function that uses them, and the
// parameter's.
//
// A type is private if its name in the library's file is, and it is an error
// if that name is taken.
func nameTypes(exports []export, chosen map[string]string, trim string) ([]*cType, error) {
	taken := takenNames(exports, trim)
	// Others must not take these names.
	reserved := map[string]string{} // By the type's Zig name.
	owners := map[string]string{}   // The Zig names of the types with them.
	for _, name := range slices.Sorted(maps.Keys(chosen)) {
		goName := declName(chosen[name], trim)
		if token.IsIdentifier(chosen[name]) && token.IsIdentifier(goName) && token.IsExported(goName) && !taken[goName] {
			taken[goName], reserved[name] = true, goName
		} else if isPrivate(chosen[name]) {
			if !token.IsIdentifier(goName) || owners[goName] != "" || taken[goName] {
				what := "a function's"
				if owners[goName] != "" {
					what = owners[goName] + "'s"
				}
				return nil, fmt.Errorf("the type %s would be called %s in Go, which is %s name. Rename one of them", chosen[name], goName, what)
			}
			taken[goName], reserved[name] = true, goName
		}
		owners[goName] = chosen[name]
	}
	var all []*cType
	names := map[string]string{} // By the type's key.
	var enums []*cType           // Including those that are the same.
	var visit func(t *cType, fallback string)
	visit = func(t *cType, fallback string) {
		switch t.kind {
		case cScalar, cOuter:
			return
		case cArray, cSlice, cOptional:
			visit(t.elem, fallback)
			return
		}
		key := t.key()
		name, seen := names[key]
		if reservedName := reserved[t.name]; !seen && reservedName != "" {
			name, seen = reservedName, true
			delete(reserved, t.name)
			names[key] = name
			all = append(all, t)
		}
		if !seen {
			for _, candidate := range append(typeNames(t.name, trim), fallback) {
				if name = candidate; !taken[name] {
					break
				}
			}
			for taken[name] {
				name += "_"
			}
			taken[name], names[key] = true, name
			all = append(all, t)
		}
		t.goName = name
		if t.kind == cEnum {
			enums = append(enums, t)
		}
		for i, field := range t.goFields() {
			if field != "" {
				visit(t.fields[i].typ, name+field)
			}
		}
	}
	// Private functions' last, so that a type that public ones use too is
	// named after one of those, and is public.
	private := func(i int) int {
		if f := exports[i].function; f != nil && isPrivate(f.name) {
			return 1
		}
		return 0
	}
	order := slices.Collect(func(yield func(int) bool) {
		for i := range exports {
			if !yield(i) {
				return
			}
		}
	})
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(private(a), private(b)) })
	for _, i := range order {
		e := &exports[i]
		function := e.goName(trim)
		if e.rows != nil {
			visit(e.rows.row, function+"Row")
			continue
		}
		if f := e.function; f != nil {
			for j, p := range e.goParams() {
				if t := p.valueParam.typ; t != nil {
					visit(t, function+exportedName(paramName(p.name, j), ""))
				}
			}
			if f.result.typ != nil {
				visit(f.result.typ, function+"Result")
			}
		}
		for j := range e.params {
			if p := &e.params[j]; p.typ.kind == kindStruct {
				visit(p.typ.ctype, function+exportedName(paramName(p.name, j), ""))
				p.typ.name = p.typ.ctype.goName
			}
		}
		if e.out != nil && e.out.kind == kindStruct {
			visit(e.out.ctype, function+"Result")
			e.out.name = e.out.ctype.goName
		}
		if e.result != nil && e.result.kind == kindStruct {
			visit(e.result.ctype, function+"Result")
			e.result.name = e.result.ctype.goName
		}
	}
	// After types, whose names matter more.
	valueNames := map[string]string{} // By the type's name in Go, and the value's.
	for _, t := range enums {
		for i, v := range t.values {
			key := t.goName + " " + v.name
			name, seen := valueNames[key]
			if !seen {
				if name = t.goName + exportedName(v.name, ""); !token.IsIdentifier(name) {
					name = ""
				}
				for taken[name] {
					name += "_"
				}
				if name != "" {
					taken[name] = true
				}
				valueNames[key] = name
			}
			t.values[i].goName = name
		}
	}
	return all, nil
}

// typeNames returns Go names for a type with a Zig or C name, best first.
func typeNames(name, trim string) []string {
	if name == "" || strings.ContainsAny(name, "(){}<>, ") || strings.Contains(name, "__struct_") || strings.Contains(name, "__union_") ||
		strings.Contains(name, "__anon_") {
		return nil
	}
	var names []string
	parts := strings.Split(name, ".")
	for i := range slices.Backward(parts) {
		n := exportedName(strings.Join(parts[i:], "_"), trim)
		if len(n) >= 2 && token.IsIdentifier(n) && token.IsExported(n) {
			names = append(names, n)
		}
	}
	return names
}

// typeDecls declares a struct's or union's Go type, and a union's methods.
func (s *source) typeDecls(t *cType, docs libraryDocs) []ast.Decl {
	if t.kind == cEnum {
		return s.enumDecls(t, docs)
	}
	what := "the struct"
	if t.kind == cUnion {
		what = "the union"
	}
	names := t.goFields()
	doc := fmt.Sprintf("%s is %s %s.", t.goName, what, t.name)
	if typeNames(t.name, "") == nil {
		doc = fmt.Sprintf("%s is %s the library has no name for.", t.goName, strings.Replace(what, "the", "a", 1))
	}
	if t.kind == cUnion {
		doc += " Its methods return pointers to its members, which share its memory."
	}
	lines := docs.typeComment(t)
	if lines == nil {
		lines = wrapComment(doc)
	}
	comment := s.docComment(lines)
	spec := &ast.TypeSpec{Name: identAt(s.nl(), t.goName)}
	decls := []ast.Decl{&ast.GenDecl{Doc: comment, Tok: token.TYPE, TokPos: spec.Name.NamePos, Specs: []ast.Spec{spec}}}
	if t.kind == cStruct {
		fields := &ast.FieldList{Opening: spec.Name.NamePos}
		for i, f := range t.fields {
			field := &ast.Field{Type: typeExpr(f.typ.goExpr())}
			if doc := goComment(names[i], docs.fields[t.name][f.name]); doc != nil {
				field.Doc = s.docComment(doc)
			}
			field.Names = []*ast.Ident{identAt(s.nl(), names[i])}
			fields.List = append(fields.List, field)
		}
		fields.Closing = s.nl()
		spec.Type = &ast.StructType{Struct: spec.Name.NamePos, Fields: fields}
		return decls
	}
	spec.Type = typeExpr(t.unionStorage())
	for i, f := range t.fields {
		if names[i] == "" {
			continue
		}
		s.blank()
		method := &ast.FuncDecl{
			Doc:  s.comment(fmt.Sprintf("%s returns the member %s.", names[i], f.name)),
			Recv: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{ident("u")}, Type: typeExpr("*" + t.goName)}}},
			Name: ident(names[i]),
			Type: &ast.FuncType{Func: s.nl(), Params: &ast.FieldList{}, Results: &ast.FieldList{
				List: []*ast.Field{{Type: typeExpr("*" + f.typ.goExpr())}},
			}},
		}
		method.Body = &ast.BlockStmt{Lbrace: method.Type.Func, List: []ast.Stmt{&ast.ReturnStmt{Return: s.nl(), Results: []ast.Expr{
			callExpr(&ast.ParenExpr{X: typeExpr("*" + f.typ.goExpr())}, callExpr(selector("unsafe", "Pointer"), ident("u"))),
		}}}}
		method.Body.Rbrace = s.nl()
		decls = append(decls, method)
	}
	return decls
}

// blockWrapper returns the statements that call e, with these values for its
// parameters, through its adapter. invoke makes the call. For a pub function,
// results are what to return, and after are more statements before it.
//
// The block's fields match those blockAdapter gives it. It is on the
// goroutine's stack, if it can be: see callArgs in the runtime. What its
// pointers refer to is on the heap, through zig.Heap. Otherwise, the block
// escapes, through zig.Ptr, and so does all of that. While it is alive, so
// are they.
func (s *source) blockWrapper(e export, params []ast.Expr, results func(ast.Expr) []ast.Expr, after func() []ast.Stmt, invoke func(pos token.Pos, args ...ast.Expr) *ast.CallExpr) []ast.Stmt {
	onStack := e.blockOnStack()
	heap := func(x ast.Expr) ast.Expr {
		if onStack {
			return callExpr(selector("zig", "Heap"), x)
		}
		return x
	}
	start := s.nl()
	var fields []structField
	field := func(name, goType string, value ast.Expr) {
		fields = append(fields, structField{name, goType, value})
	}
	for i, p := range e.params {
		name, param := fmt.Sprintf("a%d", i), params[i]
		switch p.typ.kind {
		case kindString:
			field(name, "unsafe.Pointer", heap(callExpr(selector("zig", "TextData"), param)))
			field(name+"Len", "uintptr", callExpr(ident("uintptr"), callExpr(ident("len"), param)))
		case kindSlice:
			field(name, "unsafe.Pointer", heap(callExpr(selector("unsafe", "Pointer"), callExpr(selector("unsafe", "SliceData"), param))))
			field(name+"Len", "uintptr", callExpr(ident("uintptr"), callExpr(ident("len"), param)))
		case kindPointer:
			// Others are zigo's own, and are already where they need to be.
			if _, ok := param.(*ast.Ident); ok && onStack {
				if p.typ.name == "unsafe.Pointer" {
					param = heap(param)
				} else {
					param = callExpr(&ast.ParenExpr{X: typeExpr(p.typ.name)}, heap(callExpr(selector("unsafe", "Pointer"), param)))
				}
			}
			field(name, p.typ.name, param)
		default:
			field(name, p.typ.name, param)
		}
	}
	if e.result != nil {
		field("r", resultType(*e.result), nil)
	}
	var block ast.Expr = s.structLit(start, fields)
	var address ast.Expr = ident("zigoArgs")
	if onStack {
		address = &ast.UnaryExpr{Op: token.AND, X: address}
	} else {
		block = &ast.UnaryExpr{Op: token.AND, X: block}
	}
	argument := callExpr(selector("unsafe", "Pointer"), address)
	if !onStack {
		argument = callExpr(selector("zig", "Ptr"), argument)
	}
	stmts := []ast.Stmt{
		&ast.AssignStmt{Lhs: []ast.Expr{identAt(start, "zigoArgs")}, Tok: token.DEFINE, Rhs: []ast.Expr{block}},
		&ast.ExprStmt{X: invoke(s.nl(), argument)},
	}
	stmts = append(stmts, after()...)
	pos := s.nl()
	stmts = append(stmts, &ast.ExprStmt{X: callExpr(&ast.SelectorExpr{X: identAt(pos, "runtime"), Sel: ident("KeepAlive")}, address)})
	switch {
	case e.function != nil && e.function.result.mode == modeEnum:
		stmts = append(stmts, &ast.ReturnStmt{Return: s.nl(), Results: []ast.Expr{callExpr(typeExpr(e.resultTypes()[0]), selector("zigoArgs", "r"))}})
	case e.hasOut() || e.fails():
		stmts = append(stmts, &ast.ReturnStmt{Return: s.nl(), Results: results(callExpr(ident("uintptr"), selector("zigoArgs", "r")))})
	case e.result != nil:
		// It already has the right type.
		stmts = append(stmts, &ast.ReturnStmt{Return: s.nl(), Results: []ast.Expr{selector("zigoArgs", "r")}})
	}
	return stmts
}

// blockOnStack reports whether e's block can be on the goroutine's stack.
// Calls that have a std.Io can return to Go, which can then move the stack.
// With pointers in structs, what those refer to would not be on the heap.
func (e export) blockOnStack() bool {
	hasPointer := func(t goType) bool { return t.kind == kindStruct && t.ctype.hasPointer() }
	return e.adapter() == blockAdapter && !e.usesIO() && (e.result == nil || !hasPointer(*e.result)) &&
		!slices.ContainsFunc(e.params, func(p param) bool { return hasPointer(p.typ) })
}

// structField is a field of a struct in generated code. Without a value, it
// is 0.
type structField struct {
	name, goType string
	value        ast.Expr
}

// structLit is a value of a struct type without a name. Its first line is at
// start.
func (s *source) structLit(start token.Pos, fields []structField) *ast.CompositeLit {
	typ := &ast.StructType{Struct: start, Fields: &ast.FieldList{Opening: start}}
	for _, f := range fields {
		typ.Fields.List = append(typ.Fields.List, &ast.Field{Names: []*ast.Ident{identAt(s.nl(), f.name)}, Type: typeExpr(f.goType)})
	}
	typ.Fields.Closing = s.nl()
	lit := &ast.CompositeLit{Type: typ, Lbrace: typ.Fields.Closing}
	for _, f := range fields {
		if f.value != nil {
			lit.Elts = append(lit.Elts, &ast.KeyValueExpr{Key: identAt(s.nl(), f.name), Value: f.value})
		}
	}
	if len(lit.Elts) > 0 {
		lit.Rbrace = s.nl()
	}
	return lit
}
