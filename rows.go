package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// Streams and bulk input pass many rows in each call. zig/rows.zig makes a
// function for each, and a description of it, which zigo reads from the
// library's object file. Debug info would not do: it does not have Zig's
// names for errors and slices, or where Go expects a row's fields.

const (
	streamPrefix = "zigo_stream_"
	eachPrefix   = "zigo_each_"
	schemaPrefix = "zigo_schema_"
)

// rowFunc is a zigo.stream or zigo.forEach.
type rowFunc struct {
	input  bool   // Whether it is a zigo.forEach.
	name   string // Its name in Go, before exportedName.
	source string // The Zig iterator's or function's type.
	fails  bool   // Whether it can return an error.
	// maxRows is the most rows in a batch. heldSize is the size of a row in
	// Zig, for streams with text, or 0.
	maxRows, heldSize uint64
	row               *cType
	// errors are the names of the errors it can return on any platform, or
	// empty for anyerror.
	errors []string
}

// symbol is the name of the function in the library.
func (f *rowFunc) symbol() string {
	if f.input {
		return eachPrefix + f.name
	}
	return streamPrefix + f.name
}

// shape describes everything generated code depends on.
func (f *rowFunc) shape() string {
	return fmt.Sprintf("%s fails=%v max=%d held=%d %s", f.symbol(), f.fails, f.maxRows, f.heldSize, f.row.shape())
}

func isRowSymbol(name string) bool {
	return strings.HasPrefix(name, streamPrefix) || strings.HasPrefix(name, eachPrefix)
}

// readSchemas reads the descriptions in an object file, of its streams and
// bulk input functions, and of its pub functions named with prefix.
func (img *image) readSchemas(path, prefix string) error {
	symbols, err := readObject(path)
	if err != nil {
		return err
	}
	img.rowFuncs, img.functionsBySymbol = map[string]*rowFunc{}, map[string]*zigFunction{}
	for _, s := range symbols {
		if !strings.HasPrefix(s.name, schemaPrefix) || s.undefined {
			continue
		}
		if name, ok := strings.CutPrefix(s.name, schemaPrefix+"function_"); ok {
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			fn, err := readFunction(string(s.data))
			if err != nil {
				return fmt.Errorf("%s: %w", s.name, err)
			}
			img.functionsBySymbol[fn.symbol()] = fn
			continue
		}
		fn, err := readRowFunc(string(s.data))
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		img.rowFuncs[fn.symbol()] = fn
	}
	return nil
}

// readRowFunc reads what schemaText in rows.zig writes, and ignores anything
// after it. It checks that the row's layout is the one Go's compiler will
// use.
func readRowFunc(schema string) (*rowFunc, error) {
	parts := strings.Split(schema, "\x00")
	const header = 9
	var numbers [4]uint64 // The last is how many fields there are.
	if len(parts) < header+1 {
		return nil, errors.New("its description is malformed")
	}
	for i := range numbers {
		var err error
		if numbers[i], err = strconv.ParseUint(parts[5+i], 10, 31); err != nil {
			return nil, fmt.Errorf("its description is malformed: %w", err)
		}
	}
	if numbers[3] == 0 || uint64(len(parts)-header) <= 3*numbers[3] {
		return nil, errors.New("its description is malformed")
	}
	names := parts[header+3*numbers[3]:]
	count, err := strconv.ParseUint(names[0], 10, 31)
	if err != nil || uint64(len(names)) <= count+1 {
		return nil, errors.New("its description is malformed")
	}
	f := &rowFunc{
		input: parts[0] == "each", name: parts[1], source: parts[2], fails: parts[4] == "true",
		maxRows: numbers[0], heldSize: numbers[1],
		row:    &cType{kind: cStruct, name: parts[3], align: 1},
		errors: slices.Clone(names[1 : 1+count]),
	}
	if !isGoFunctionName(f.name) {
		return nil, fmt.Errorf("%q does not make a Go function's name", f.name)
	}
	for field := parts[header : header+3*numbers[3]]; len(field) > 0; field = field[3:] {
		typ, err := rowFieldType(field[1])
		if err != nil {
			return nil, err
		}
		offset := roundUp(f.row.size, typ.align)
		if field[2] != strconv.FormatInt(offset, 10) {
			return nil, fmt.Errorf("field %s is at offset %s, but at %d in Go", field[0], field[2], offset)
		}
		f.row.fields = append(f.row.fields, cField{name: field[0], typ: typ, offset: offset})
		f.row.size, f.row.align = offset+typ.size, max(f.row.align, typ.align)
	}
	f.row.size = roundUp(f.row.size, f.row.align)
	if f.row.size != int64(numbers[2]) {
		return nil, fmt.Errorf("a row has %d bytes, but %d in Go", numbers[2], f.row.size)
	}
	return f, nil
}

func rowFieldType(name string) (*cType, error) {
	sizes := map[string]int64{
		"bool": 1, "int8": 1, "uint8": 1, "int16": 2, "uint16": 2, "int32": 4, "uint32": 4, "float32": 4,
		"int64": 8, "uint64": 8, "float64": 8, "int": 8, "uint": 8,
	}
	if name == "string" {
		return &cType{kind: cScalar, scalar: goType{kind: kindString, name: name}, size: 16, align: 8}, nil
	}
	size, ok := sizes[name]
	if !ok {
		return nil, fmt.Errorf("unknown type %q", name)
	}
	return &cType{kind: cScalar, scalar: goType{kind: kindInt, name: name, size: size}, size: size, align: size}, nil
}

// addRowFuncs sets the rows of exports that are streams or bulk input. It
// checks that each is there, and the same on every platform.
func addRowFuncs(exports []export, funcs map[string]*rowFunc, images map[string]*image) error {
	found := 0
	for i := range exports {
		e := &exports[i]
		if f, ok := funcs[e.name]; ok {
			e.rows = f
			found++
		} else if isRowSymbol(e.name) {
			return fmt.Errorf("export fn %s: names that start with %s or %s are for zigo.stream and zigo.forEach", e.name, streamPrefix, eachPrefix)
		}
	}
	if found != len(funcs) {
		return fmt.Errorf("the library has %d streams and bulk input functions, but zigo can only call %d", len(funcs), found)
	}
	for _, t := range builtTargets(images) {
		for symbol, f := range funcs {
			other, ok := images[t.String()].rowFuncs[symbol]
			if !ok || other.shape() != f.shape() {
				return fmt.Errorf("%s has different rows, or is missing, on %s", f.name, t)
			}
			f.errors = append(f.errors, other.errors...)
		}
	}
	return nil
}

// textFields returns the Go names of a row's fields that are strings.
func (f *rowFunc) textFields() []string {
	var names []string
	for i, name := range f.row.goFields() {
		if f.row.fields[i].typ.scalar.kind == kindString {
			names = append(names, name)
		}
	}
	return names
}

// rawName is the name of the Go type for a stream's rows as Zig writes them,
// where strings are zig.Text. Rows without strings do not need one.
func (f *rowFunc) rawName() string {
	if f.input || len(f.textFields()) == 0 {
		return f.row.goName
	}
	return "zigoRaw" + f.row.goName
}

// rawDecl declares the type rawName names.
func (s *source) rawDecl(f *rowFunc) ast.Decl {
	doc := s.comment(fmt.Sprintf("%s is %s as Zig writes it.", f.rawName(), f.row.goName))
	spec := &ast.TypeSpec{Name: identAt(s.nl(), f.rawName())}
	fields := &ast.FieldList{Opening: spec.Name.NamePos}
	for i, name := range f.row.goFields() {
		typ := typeExpr(f.row.fields[i].typ.goExpr())
		if f.row.fields[i].typ.scalar.kind == kindString {
			typ = selector("zig", "Text")
		}
		fields.List = append(fields.List, &ast.Field{Names: []*ast.Ident{identAt(s.nl(), name)}, Type: typ})
	}
	fields.Closing = s.nl()
	spec.Type = &ast.StructType{Struct: spec.Name.NamePos, Fields: fields}
	return &ast.GenDecl{Doc: doc, Tok: token.TYPE, TokPos: spec.Name.NamePos, Specs: []ast.Spec{spec}}
}

// rowWrapper is the Go function for a stream or bulk input.
func (s *source) rowWrapper(e export, trim string) *ast.FuncDecl {
	f, name := e.rows, e.goName(trim)
	var doc string
	switch {
	case f.input:
		doc = fmt.Sprintf("%s passes each of rows to the Zig function %s, with context, which must point to its first parameter's type.", name, f.name)
		if f.maxRows > 1 {
			doc += fmt.Sprintf(" It calls Zig once for up to %d rows, so the function can get a row after rows has moved on to later ones.", f.maxRows)
		}
		if f.fails {
			doc += " It returns how many rows succeeded, and stops at the first that fails. Any that rows has already returned after it are not used."
		}
	default:
		doc = fmt.Sprintf("%s returns the rows of the Zig iterator %s at context.", name, f.source)
		if f.maxRows > 1 {
			doc += fmt.Sprintf(" It reads up to %d at a time, so the iterator can be ahead of the loop.", f.maxRows)
		}
		if f.fails {
			doc += " If it fails, the last row is empty, and comes with the error."
		}
		doc += " Do not use one in two goroutines at once. After a loop stops early, another loop over the same result continues with the next row, but a new call can miss rows that were already read."
	}
	fn := &ast.FuncDecl{Doc: s.comment(wrapComment(doc)...), Name: ident(name), Type: &ast.FuncType{Params: &ast.FieldList{}}}
	fn.Type.Func = s.nl()
	body := &ast.BlockStmt{Lbrace: fn.Type.Func}
	fn.Body = body
	fn.Type.Params.List = []*ast.Field{{Names: []*ast.Ident{ident("context")}, Type: selector("unsafe", "Pointer")}}

	define := func(name string, value ast.Expr) {
		body.List = append(body.List, &ast.AssignStmt{Lhs: []ast.Expr{identAt(s.nl(), name)}, Tok: token.DEFINE, Rhs: []ast.Expr{value}})
	}
	create := func(function, typ string, args ...ast.Expr) ast.Expr {
		return callExpr(&ast.IndexExpr{X: selector("zig", function), Index: ident(typ)},
			append([]ast.Expr{ident("zigoLib"), selector(implDir, offsetName(e)), ident("context"), intLit(f.maxRows)}, args...)...)
	}
	row := ident(f.row.goName)

	if f.input {
		fn.Type.Params.List = append(fn.Type.Params.List,
			&ast.Field{Names: []*ast.Ident{ident("rows")}, Type: &ast.IndexExpr{X: selector("iter", "Seq"), Index: row}})
		define("in", create("NewInput", f.row.goName))
		var text ast.Expr = intLit(0)
		for i, field := range f.textFields() {
			length := callExpr(ident("len"), selector("row", field))
			if i == 0 {
				text = length
			} else {
				text = &ast.BinaryExpr{X: text, Op: token.ADD, Y: length}
			}
		}
		loop := &ast.RangeStmt{For: s.nl(), Key: ident("row"), Tok: token.DEFINE, X: ident("rows"), Body: &ast.BlockStmt{}}
		stop := &ast.IfStmt{If: s.nl(), Cond: &ast.UnaryExpr{Op: token.NOT, X: callExpr(selector("in", "Add"), ident("row"), text)}, Body: &ast.BlockStmt{}}
		stop.Body.List = []ast.Stmt{&ast.BranchStmt{TokPos: s.nl(), Tok: token.BREAK}}
		stop.Body.Rbrace = s.nl()
		loop.Body.List = []ast.Stmt{stop}
		loop.Body.Rbrace = s.nl()
		body.List = append(body.List, loop)
		done := callExpr(&ast.SelectorExpr{X: identAt(s.nl(), "in"), Sel: ident("Done")})
		if f.fails {
			fn.Type.Results = &ast.FieldList{List: []*ast.Field{{Type: ident("int")}, {Type: ident("error")}}}
			body.List = append(body.List, &ast.ReturnStmt{Return: done.Pos(), Results: []ast.Expr{done}})
		} else {
			body.List = append(body.List, &ast.ExprStmt{X: done})
		}
		body.Rbrace = s.nl()
		return fn
	}

	yieldType := &ast.FuncType{
		Params:  &ast.FieldList{List: []*ast.Field{{Type: row}}},
		Results: &ast.FieldList{List: []*ast.Field{{Type: ident("bool")}}},
	}
	var seq ast.Expr = &ast.IndexExpr{X: selector("iter", "Seq"), Index: row}
	if f.fails {
		yieldType.Params.List = append(yieldType.Params.List, &ast.Field{Type: ident("error")})
		seq = &ast.IndexListExpr{X: selector("iter", "Seq2"), Indices: []ast.Expr{row, ident("error")}}
	}
	fn.Type.Results = &ast.FieldList{List: []*ast.Field{{Type: seq}}}
	define("s", create("NewStream", f.rawName(), intLit(f.heldSize)))

	lit := &ast.FuncLit{Type: &ast.FuncType{Params: &ast.FieldList{
		List: []*ast.Field{{Names: []*ast.Ident{ident("yield")}, Type: yieldType}},
	}}, Body: &ast.BlockStmt{}}
	ret := &ast.ReturnStmt{Return: s.nl(), Results: []ast.Expr{lit}}
	lit.Type.Func, lit.Body.Lbrace = ret.Return, ret.Return

	loop := &ast.ForStmt{For: s.nl(), Cond: callExpr(selector("s", "Next")), Body: &ast.BlockStmt{}}
	var value ast.Expr = &ast.StarExpr{X: callExpr(selector("s", "Row"))}
	if f.rawName() != f.row.goName {
		assign := &ast.AssignStmt{Lhs: []ast.Expr{identAt(s.nl(), "r")}, Tok: token.DEFINE, Rhs: []ast.Expr{callExpr(selector("s", "Row"))}}
		loop.Body.List = append(loop.Body.List, assign)
		build := &ast.AssignStmt{Lhs: []ast.Expr{identAt(s.nl(), "row")}, Tok: token.DEFINE}
		composite := &ast.CompositeLit{Type: row, Lbrace: build.Pos()}
		for i, name := range f.row.goFields() {
			var v ast.Expr = selector("r", name)
			if f.row.fields[i].typ.scalar.kind == kindString {
				v = callExpr(selector("s", "Text"), v)
			}
			composite.Elts = append(composite.Elts, s.field(name, v))
		}
		composite.Rbrace = s.nl()
		build.Rhs = []ast.Expr{composite}
		loop.Body.List = append(loop.Body.List, build)
		value = ident("row")
	}
	results := []ast.Expr{value}
	if f.fails {
		results = append(results, ident("nil"))
	}
	stop := &ast.IfStmt{If: s.nl(), Cond: &ast.UnaryExpr{Op: token.NOT, X: callExpr(ident("yield"), results...)}, Body: &ast.BlockStmt{}}
	stop.Body.List = []ast.Stmt{&ast.ReturnStmt{Return: s.nl()}}
	stop.Body.Rbrace = s.nl()
	loop.Body.List = append(loop.Body.List, stop)
	loop.Body.Rbrace = s.nl()
	lit.Body.List = append(lit.Body.List, loop)
	if f.fails {
		check := &ast.IfStmt{If: s.nl(), Body: &ast.BlockStmt{},
			Init: &ast.AssignStmt{Lhs: []ast.Expr{ident("err")}, Tok: token.DEFINE, Rhs: []ast.Expr{callExpr(selector("s", "Err"))}},
			Cond: &ast.BinaryExpr{X: ident("err"), Op: token.NEQ, Y: ident("nil")},
		}
		check.Body.List = []ast.Stmt{&ast.ExprStmt{X: callExpr(&ast.Ident{NamePos: s.nl(), Name: "yield"}, &ast.CompositeLit{Type: row}, ident("err"))}}
		check.Body.Rbrace = s.nl()
		lit.Body.List = append(lit.Body.List, check)
	}
	lit.Body.Rbrace = s.nl()
	body.List = append(body.List, ret)
	body.Rbrace = s.nl()
	return fn
}
