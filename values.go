package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Zig's structs, enums, slices and optional values become Go's own types.
// Zig can lay out its types in any way, so zig/zigo/values.zig converts
// between the two. It describes each type as it is in Go, and zigo checks
// that Go lays it out in the same way.

// paramMode is how a pub function's C function takes a parameter, or returns
// a result. It has the names of Mode in functions.zig, which describes them.
type paramMode string

const (
	modeDirect       paramMode = "direct"
	modeAllocator    paramMode = "allocator"
	modeIO           paramMode = "io"
	modeEnum         paramMode = "enum"
	modeValue        paramMode = "value"
	modeOptional     paramMode = "optional"
	modePointer      paramMode = "pointer"
	modeConstPointer paramMode = "const_pointer"
)

// valueParam is a parameter or result of a pub function.
type valueParam struct {
	mode paramMode
	// typ is its type in Go, or what that points to, or nil if the debug
	// info's type is used.
	typ *cType
}

// passed reports whether the C function has the parameter.
func (p valueParam) passed() bool { return p.mode != modeAllocator && p.mode != modeIO }

// changed reports whether Zig can change the pointers in what a parameter
// points to.
func (p valueParam) changed() bool { return p.mode == modePointer && p.typ.hasPointer() }

// copied are the types of what has pointers to Zig's memory after the call,
// which must be copied.
func (f *zigFunction) copied() []*cType {
	var types []*cType
	for _, p := range f.params {
		if p.changed() {
			types = append(types, p.typ)
		}
	}
	if f.result.mode == modeValue && f.result.typ.hasPointer() {
		types = append(types, f.result.typ)
	}
	return types
}

// usesCopier reports whether copying a t uses a zig.Copier: for strings, and
// in functions that copy structs.
func (t *cType) usesCopier() bool {
	switch t.kind {
	case cArray, cSlice, cOptional:
		return t.elem.usesCopier()
	}
	return t.hasPointer()
}

// describedReader reads strings that each end with a 0. After one that is
// missing or malformed, err is set, and it only returns zero values.
type describedReader struct {
	parts []string // What is left.
	err   error
}

var errDescription = errors.New("its description is malformed")

func newDescribedReader(text string) *describedReader {
	parts := strings.Split(text, "\x00")
	// After the last 0.
	return &describedReader{parts: parts[:len(parts)-1]}
}

func (r *describedReader) text() string {
	if r.err != nil || len(r.parts) == 0 {
		r.err = errors.Join(r.err, errDescription)
		r.parts = nil
		return ""
	}
	text := r.parts[0]
	r.parts = r.parts[1:]
	return text
}

func (r *describedReader) bool() bool {
	text := r.text()
	if text != "true" && text != "false" {
		r.fail(errDescription)
	}
	return text == "true"
}

// count reads how many things there are. Each has at least one string.
func (r *describedReader) count() int {
	n := r.number()
	if n > int64(len(r.parts)) {
		r.fail(errDescription)
		return 0
	}
	return int(n)
}

func (r *describedReader) number() int64 {
	n, err := strconv.ParseInt(r.text(), 10, 64)
	if err != nil || n < 0 || n > 1<<40 {
		r.fail(errDescription)
		return 0
	}
	return n
}

func (r *describedReader) names() []string {
	names := make([]string, r.count())
	for i := range names {
		names[i] = r.text()
	}
	return names
}

func (r *describedReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.parts = nil
}

func (r *describedReader) param() valueParam {
	p := valueParam{mode: paramMode(r.text())}
	switch p.mode {
	case modeDirect, modeAllocator, modeIO:
	case modeEnum, modeValue, modeOptional, modePointer, modeConstPointer:
		p.typ = r.valueType(nil)
	default:
		r.fail(errDescription)
	}
	return p
}

// valueType reads what describe in values.zig writes. outer are the structs
// that it is in.
func (r *describedReader) valueType(outer []*cType) *cType {
	kind := r.text()
	switch kind {
	case "slice":
		return &cType{kind: cSlice, elem: r.valueType(outer), size: 24, align: 8}
	case "optional":
		return &cType{kind: cOptional, elem: r.valueType(outer), size: 8, align: 8}
	case "array":
		n := r.number()
		elem := r.valueType(outer)
		if elem.size > 0 && n > 1<<40/elem.size {
			r.fail(errDescription)
		}
		return &cType{kind: cArray, elem: elem, count: n, size: n * elem.size, align: elem.align}
	case "enum":
		t := &cType{kind: cEnum, name: r.text()}
		base := r.valueType(nil)
		t.scalar, t.size, t.align = base.scalar, base.size, base.align
		for range r.count() {
			v := enumValue{name: r.text(), value: r.text()}
			if _, ok := parseEnumValue(v.value); !ok {
				r.fail(errDescription)
			}
			t.values = append(t.values, v)
		}
		return t
	case "outer":
		name := r.text()
		for _, o := range outer {
			if o.name == name {
				// Only slices can have one, so its layout does not matter.
				return &cType{kind: cOuter, name: name, elem: o, size: 8, align: 8}
			}
		}
		r.fail(errDescription)
	case "struct":
		t := &cType{kind: cStruct, name: r.text(), align: 1}
		size := r.number()
		for range r.count() {
			name, at := r.text(), r.number()
			typ := r.valueType(append(slices.Clone(outer), t))
			offset := roundUp(t.size, typ.align)
			if offset != at {
				r.fail(fmt.Errorf("%s's field %s is at offset %d, but at %d in Go", t.name, name, at, offset))
			}
			t.fields = append(t.fields, cField{name: name, typ: typ, offset: offset})
			t.size, t.align = offset+typ.size, max(t.align, typ.align)
		}
		t.size = roundUp(t.size, t.align)
		if t.size != size {
			r.fail(fmt.Errorf("%s has %d bytes, but %d in Go", t.name, size, t.size))
		}
		return t
	default:
		if t, err := rowFieldType(kind); err == nil {
			return t
		}
		r.fail(errDescription)
	}
	return &cType{scalar: goType{name: "uint8"}, size: 1, align: 1}
}

func parseEnumValue(s string) (ast.Expr, bool) {
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		return intLit(n), true
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return signedLit(n), true
	}
	return nil, false
}

// anonymousNumber is in Zig's names for types without one. It can be
// different on each platform.
var anonymousNumber = regexp.MustCompile(`__(anon|struct|enum|union|opaque)_[0-9]+`)

// goParam is a parameter of an export's Go function.
type goParam struct {
	valueParam
	name   string // In Zig.
	goName string
	// typ is its type in Go. If mode is direct, the C function's parameter
	// has it too.
	typ goType
}

// isText reports whether p is text that Go passes as it is, rather than
// converted: a []const u8, or an exported function's zigo.String.
func (p goParam) isText() bool {
	return p.mode == modeDirect && p.typ.kind == kindString
}

// avoiding returns a parameter's name, changed if it is one that e must
// avoid.
func (e export) avoiding(name string) string {
	for e.avoid[name] {
		name += "_"
	}
	return name
}

// goParams are the parameters of e's Go function.
func (e export) goParams() []goParam {
	var params []goParam
	if e.function == nil {
		for i, p := range e.params {
			params = append(params, goParam{valueParam{mode: modeDirect}, p.name, e.avoiding(paramName(p.name, i)), p.typ})
		}
		return params
	}
	i := 0
	for n, p := range e.function.params {
		if !p.passed() {
			continue
		}
		param := goParam{valueParam: p, typ: e.params[i].typ}
		if n < len(e.parameterNames) {
			param.name = e.parameterNames[n]
		}
		param.goName = paramName(param.name, i)
		if e.usesIO() && param.goName == contextParam {
			param.goName += "_"
		}
		param.goName = e.avoiding(param.goName)
		switch p.mode {
		case modeEnum, modeValue:
			param.typ.name = p.typ.goExpr()
		case modeOptional, modePointer, modeConstPointer:
			param.typ.name = "*" + p.typ.goExpr()
		}
		params = append(params, param)
		i++
	}
	return params
}

// resultTypes are the types of what e's Go function returns.
func (e export) resultTypes() []string {
	var types []string
	f := e.function
	switch {
	case f != nil && f.result.typ != nil:
		types = append(types, f.result.typ.goExpr())
	case e.out != nil:
		types = append(types, resultType(*e.out))
	case e.result != nil && (f == nil || !f.fails):
		types = append(types, resultType(*e.result))
	}
	if f != nil && f.optional {
		types = append(types, "bool")
	}
	if f != nil && f.fails {
		types = append(types, "error")
	}
	return types
}

// hasOut reports whether e has a variable for its result.
func (e export) hasOut() bool { return e.function != nil && e.function.out }

// usesValues reports whether e uses values.go in the runtime.
func (e export) usesValues() bool { return e.function != nil && (e.function.memory || e.copies()) }

// usesIO reports whether e has a std.Io, so it has a Go context.
func (e export) usesIO() bool {
	return e.function != nil && slices.ContainsFunc(e.function.params, func(p valueParam) bool { return p.mode == modeIO })
}

// contextParam is the name of the context, which is the first parameter.
const contextParam = "ctx"

// copies reports whether e's Go function copies what pointers point to.
func (e export) copies() bool { return e.function != nil && len(e.function.copied()) > 0 }

// copyOf is the name of a pointer to a copy of the struct that a parameter
// points to, for Zig to change.
func copyOf(param string) string { return "zigoNew" + strings.ToUpper(param[:1]) + param[1:] }

// copyStruct is the name of the function that copies what t's pointers point
// to.
func copyStruct(t *cType) string {
	if t.kind == cOuter {
		t = t.elem
	}
	return "zigoCopy" + t.goName
}

// copyStmts returns statements that replace what v's pointers, of type t,
// point to with copies in Go's memory. depth is how many loops they are in.
func (s *source) copyStmts(copier ast.Expr, t *cType, v ast.Expr, depth int) []ast.Stmt {
	if !t.hasPointer() {
		return nil
	}
	var address ast.Expr = &ast.UnaryExpr{Op: token.AND, X: v}
	if paren, ok := v.(*ast.ParenExpr); ok {
		address = paren.X.(*ast.StarExpr).X
	}
	call := func(fun ast.Expr, args ...ast.Expr) ast.Stmt {
		setStart(fun, s.nl())
		return &ast.ExprStmt{X: callExpr(fun, args...)}
	}
	block := func(stmts []ast.Stmt) *ast.BlockStmt { return &ast.BlockStmt{List: stmts, Rbrace: s.nl()} }
	loop := func() ast.Stmt {
		i := "i"
		if depth > 0 {
			i += strconv.Itoa(depth)
		}
		f := &ast.RangeStmt{For: s.nl(), Key: ident(i), Tok: token.DEFINE, X: v}
		f.Body = block(s.copyStmts(copier, t.elem, &ast.IndexExpr{X: v, Index: ident(i)}, depth+1))
		return f
	}
	switch t.kind {
	case cScalar:
		return []ast.Stmt{call(&ast.SelectorExpr{X: copier, Sel: ident("String")}, address)}
	case cArray:
		return []ast.Stmt{loop()}
	case cSlice:
		stmts := []ast.Stmt{call(selector("zig", "CopySlice"), address)}
		if t.elem.hasPointer() {
			stmts = append(stmts, loop())
		}
		return stmts
	case cOptional:
		stmts := []ast.Stmt{call(selector("zig", "CopyPointer"), address)}
		if t.elem.hasPointer() {
			check := &ast.IfStmt{If: s.nl(), Cond: &ast.BinaryExpr{X: v, Op: token.NEQ, Y: ident("nil")}}
			check.Body = block(s.copyStmts(copier, t.elem, pointedTo(v), depth))
			stmts = append(stmts, check)
		}
		return stmts
	}
	return []ast.Stmt{call(ident(copyStruct(t)), copier, address)}
}

// pointedTo is what p points to.
func pointedTo(p ast.Expr) ast.Expr { return &ast.ParenExpr{X: &ast.StarExpr{X: p}} }

// setStart places an expression at pos.
func setStart(e ast.Expr, pos token.Pos) {
	switch e := e.(type) {
	case *ast.Ident:
		e.NamePos = pos
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			e.X = identAt(pos, x.Name)
		}
	}
}

// copyFuncs declares a function that copies what each struct's pointers
// point to, for those that exports copy.
func (s *source) copyFuncs(exports []export) []ast.Decl {
	var decls []ast.Decl
	seen := map[string]bool{}
	var visit func(t *cType)
	visit = func(t *cType) {
		switch {
		case !t.hasPointer() || t.kind == cOuter:
		case t.elem != nil:
			visit(t.elem)
		case t.kind == cStruct && !seen[t.goName]:
			seen[t.goName] = true
			s.blank()
			fn := &ast.FuncDecl{
				Doc:  s.comment(wrapComment(fmt.Sprintf("%s copies what v points to, which Zig owns, to Go's memory.", copyStruct(t)))...),
				Name: ident(copyStruct(t)),
				Type: &ast.FuncType{Func: s.nl(), Params: &ast.FieldList{List: []*ast.Field{
					{Names: []*ast.Ident{ident("c")}, Type: &ast.StarExpr{X: selector("zig", "Copier")}},
					{Names: []*ast.Ident{ident("v")}, Type: typeExpr("*" + t.goName)},
				}}},
			}
			fn.Body = &ast.BlockStmt{Lbrace: fn.Type.Func}
			for i, name := range t.goFields() {
				fn.Body.List = append(fn.Body.List, s.copyStmts(ident("c"), t.fields[i].typ, selector("v", name), 0)...)
			}
			fn.Body.Rbrace = s.nl()
			decls = append(decls, fn)
			for _, f := range t.fields {
				visit(f.typ)
			}
		}
	}
	for _, e := range exports {
		if e.function == nil {
			continue
		}
		for _, t := range e.function.copied() {
			visit(t)
		}
	}
	return decls
}

// enumDecls declares an enum and its values, whose names nameTypes sets.
func (s *source) enumDecls(t *cType, docs libraryDocs) []ast.Decl {
	doc := docs.typeComment(t)
	if doc == nil {
		doc = wrapComment(fmt.Sprintf("%s is the enum %s.", t.goName, t.name))
		if typeNames(t.name, "") == nil {
			doc = wrapComment(fmt.Sprintf("%s is an enum the library has no name for.", t.goName))
		}
	}
	comment := s.docComment(doc)
	spec := &ast.TypeSpec{Name: identAt(s.nl(), t.goName), Type: ident(t.scalar.name)}
	decls := []ast.Decl{&ast.GenDecl{Doc: comment, Tok: token.TYPE, TokPos: spec.Name.NamePos, Specs: []ast.Spec{spec}}}
	var consts []constant
	for _, v := range t.values {
		if v.goName == "" {
			continue // Its name cannot be part of one.
		}
		value, _ := parseEnumValue(v.value)
		consts = append(consts, constant{v.goName, ident(t.goName), value, goComment(v.goName, docs.fields[t.name][v.name])})
	}
	if len(consts) > 0 {
		s.blank()
		decls = append(decls, s.constants(s.comment(fmt.Sprintf("The values of %s.", t.goName)), consts))
	}
	return decls
}

// constant is a constant to declare. typ can be nil.
type constant struct {
	name       string
	typ, value ast.Expr
	doc        []string
}

// constants declares constants, with a blank line around those with
// comments, as a comment is only for the constant that follows it.
func (s *source) constants(doc *ast.CommentGroup, list []constant) ast.Decl {
	d := &ast.GenDecl{Doc: doc, Tok: token.CONST, TokPos: s.nl()}
	d.Lparen = d.TokPos
	for i, c := range list {
		if i > 0 && (c.doc != nil || list[i-1].doc != nil) {
			s.blank()
		}
		spec := &ast.ValueSpec{Type: c.typ, Values: []ast.Expr{c.value}}
		if c.doc != nil {
			spec.Doc = s.docComment(c.doc)
		}
		spec.Names = []*ast.Ident{identAt(s.nl(), c.name)}
		d.Specs = append(d.Specs, spec)
	}
	d.Rparen = s.nl()
	return d
}
