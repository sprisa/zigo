package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A pub function or type in the library's file whose name starts with an
// underscore, such as _removerDelete, gets a Go name that is not exported,
// removerDelete. The package's own Go code can call it, to wrap it, but other
// packages cannot.

// isPrivate reports whether a pub declaration's name makes it private.
func isPrivate(name string) bool {
	return len(name) > 1 && name[0] == '_' && name[1] != '_'
}

// declName returns the Go name of a pub function or type that is called
// name in the library's file. trim is removed from the front first, after a
// private one's underscore.
func declName(name, trim string) string {
	if !isPrivate(name) {
		return exportedName(name, trim)
	}
	n := exportedName(name[1:], trim)
	r, size := utf8.DecodeRuneInString(n)
	return string(unicode.ToLower(r)) + n[size:]
}

// checkPrivate checks the names of the library's pub functions and types,
// and that the API does not use private types. chosen are the types' names
// in the library's file, by their Zig names.
func checkPrivate(exports []export, types []*cType, chosen map[string]string, pkg, trim string) error {
	check := func(what, name string) error {
		if strings.HasPrefix(name, "__") {
			return fmt.Errorf("the %s %s starts with two underscores. One makes a name private in Go; use one", what, name)
		}
		if !isPrivate(name) {
			return nil
		}
		goName := declName(name, trim)
		switch {
		case token.IsKeyword(goName):
			return fmt.Errorf("the %s %s would be called %s in Go, which is a keyword. Rename it", what, name, goName)
		case !token.IsIdentifier(goName):
			return fmt.Errorf("the %s %s would be called %s in Go, which is not a valid name", what, name, goName)
		case gotypes.Universe.Lookup(goName) != nil:
			return fmt.Errorf("the %s %s would be called %s in Go, which would hide Go's own %s. Rename it", what, name, goName, goName)
		case goName == "init" || goName == "main" && pkg == "main":
			return fmt.Errorf("the %s %s would be called %s in Go, which Go uses for something else. Rename it", what, name, goName)
		case strings.HasPrefix(goName, "zigo"):
			return fmt.Errorf("the %s %s would be called %s in Go, but names that start with zigo are for the generated code. Rename it", what, name, goName)
		}
		return nil
	}
	for _, e := range exports {
		if e.function != nil && !e.internal {
			if err := check("function", e.function.name); err != nil {
				return err
			}
		}
	}
	for _, t := range types {
		if err := check("type", chosen[t.name]); err != nil {
			return err
		}
	}
	return checkPublicAPI(exports, types, chosen, trim)
}

// checkPublicAPI checks that public functions and types do not use private
// types: other packages could not name them.
func checkPublicAPI(exports []export, types []*cType, chosen map[string]string, trim string) error {
	var uses func(t *cType) *cType
	uses = func(t *cType) *cType {
		switch {
		case t == nil:
			return nil
		case t.elem != nil:
			return uses(t.elem)
		case t.kind == cStruct || t.kind == cUnion || t.kind == cEnum:
			if !token.IsExported(t.goName) {
				return t
			}
		}
		return nil
	}
	fail := func(user string, t *cType) error {
		why := "the library calls it " + chosen[t.name]
		if chosen[t.name] == "" {
			why = "it is named after a private function or type"
		}
		return fmt.Errorf("%s uses the type %s, which is private because %s.\n"+
			"Make both public, or both private", user, t.goName, why)
	}
	for _, e := range exports {
		name := e.goName(trim)
		if e.internal || !token.IsExported(name) {
			continue
		}
		var used []*cType
		if e.rows != nil {
			used = append(used, e.rows.row)
		}
		if f := e.function; f != nil {
			for _, p := range e.goParams() {
				used = append(used, p.valueParam.typ)
			}
			used = append(used, f.result.typ)
		}
		for _, p := range e.params {
			used = append(used, p.typ.ctype)
		}
		for _, t := range []*goType{e.out, e.result} {
			if t != nil {
				used = append(used, t.ctype)
			}
		}
		for _, t := range used {
			if p := uses(t); p != nil {
				return fail("The public function "+name, p)
			}
		}
	}
	for _, t := range types {
		if !token.IsExported(t.goName) {
			continue
		}
		for i, field := range t.goFields() {
			if p := uses(t.fields[i].typ); field != "" && p != nil {
				return fail(fmt.Sprintf("The field %s of the public type %s", field, t.goName), p)
			}
		}
	}
	return nil
}

// privateNames returns the Go names of the library's private functions and
// types. Parameters must not have them, or they could hide the types.
func privateNames(exports []export, types []*cType, trim string) map[string]bool {
	names := map[string]bool{}
	for _, e := range exports {
		if name := e.goName(trim); !e.internal && !token.IsExported(name) {
			names[name] = true
		}
	}
	for _, t := range types {
		if !token.IsExported(t.goName) {
			names[t.goName] = true
		}
	}
	return names
}

// declOrigins returns what each Go name of the library's functions and types
// is from, for messages.
func declOrigins(exports []export, types []*cType, chosen map[string]string, trim string) map[string]string {
	what := map[string]string{}
	for _, e := range exports {
		if !e.internal {
			what[e.goName(trim)] = "the Zig function " + e.zigName()
		}
	}
	for _, t := range types {
		if name := chosen[t.name]; name != "" {
			what[t.goName] = "the Zig type " + name
		}
	}
	return what
}

// goDecls are a Go file's names at package level, and the files it imports.
type goDecls struct {
	names   map[string]token.Pos
	imports map[string]token.Pos
}

// readDecls returns what a parsed file declares and imports.
func readDecls(f *ast.File) goDecls {
	d := goDecls{names: map[string]token.Pos{}, imports: map[string]token.Pos{}}
	add := func(id *ast.Ident) {
		if id.Name != "_" && id.Name != "init" {
			d.names[id.Name] = id.Pos()
		}
	}
	for _, decl := range f.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				add(decl.Name)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add(spec.Name)
				case *ast.ValueSpec:
					for _, id := range spec.Names {
						add(id)
					}
				case *ast.ImportSpec:
					if name := importName(spec); name != "" {
						d.imports[name] = spec.Pos()
					}
				}
			}
		}
	}
	return d
}

// importName returns the name that an import has in its file, or "" if that
// is not known: a package's name does not always end its path.
func importName(spec *ast.ImportSpec) string {
	if spec.Name != nil {
		if spec.Name.Name == "_" || spec.Name.Name == "." {
			return ""
		}
		return spec.Name.Name
	}
	p, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return ""
	}
	name := path.Base(p)
	if !token.IsIdentifier(name) || strings.HasPrefix(name, "v") && strings.Trim(name[1:], "0123456789") == "" {
		return ""
	}
	return name
}

// checkGoNames checks that zigo.go, wrappers, can be compiled with the
// package's own Go files in dir: that no names clash. what names the Zig
// function or type that each Go name in zigo.go is from, if it has one.
func checkGoNames(wrappers []byte, dir, pkg string, what map[string]string) error {
	fset := token.NewFileSet()
	generated, err := parser.ParseFile(fset, "zigo.go", wrappers, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	from := func(name string) string {
		if w := what[name]; w != "" {
			return name + ", from " + w
		}
		return name
	}
	at := func(pos token.Pos) string {
		p := fset.Position(pos)
		return fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
	}
	ours := readDecls(generated)
	// zigo checks most clashes in zigo.go before generating it.
	for _, name := range slices.Sorted(maps.Keys(ours.names)) {
		if _, ok := ours.imports[name]; ok {
			return fmt.Errorf("zigo.go would declare %s, but it imports a package with that name. Rename it", from(name))
		}
	}
	if err := checkLocals(generated, ours, from); err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	for _, file := range files {
		if filepath.Base(file) == "zigo.go" || isGenerated(file) {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, file, data, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			// Go reports that better.
			continue
		}
		if f.Name.Name != pkg || ignored(f) {
			continue
		}
		theirs := readDecls(f)
		for _, name := range slices.Sorted(maps.Keys(ours.names)) {
			if pos, ok := theirs.names[name]; ok {
				return fmt.Errorf("zigo.go would declare %s, but %s declares it too. Rename one of them", from(name), at(pos))
			}
			if pos, ok := theirs.imports[name]; ok {
				return fmt.Errorf("zigo.go would declare %s, but %s imports a package with that name. Rename one of them", from(name), at(pos))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(ours.imports)) {
			if pos, ok := theirs.names[name]; ok {
				return fmt.Errorf("%s declares %s, but zigo.go imports a package with that name. Rename it", at(pos), name)
			}
		}
	}
	return nil
}

// checkLocals checks that the generated code's variables and parameters do
// not hide its private types, which it might use there.
func checkLocals(f *ast.File, d goDecls, from func(string) string) error {
	private := map[string]bool{}
	for _, decl := range f.Decls {
		if decl, ok := decl.(*ast.GenDecl); ok && decl.Tok == token.TYPE {
			for _, spec := range decl.Specs {
				name := spec.(*ast.TypeSpec).Name.Name
				if !token.IsExported(name) && !strings.HasPrefix(name, "zigo") {
					private[name] = true
				}
			}
		}
	}
	if len(private) == 0 {
		return nil
	}
	var found string
	ast.Inspect(f, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		var ids []*ast.Ident
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Body == nil {
				return false
			}
			ids = fieldNames(n.Type.Params, n.Type.Results)
		case *ast.FuncLit:
			ids = fieldNames(n.Type.Params, n.Type.Results)
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, x := range n.Lhs {
					if id, ok := x.(*ast.Ident); ok {
						ids = append(ids, id)
					}
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				for _, x := range []ast.Expr{n.Key, n.Value} {
					if id, ok := x.(*ast.Ident); ok {
						ids = append(ids, id)
					}
				}
			}
		case *ast.DeclStmt:
			if decl, ok := n.Decl.(*ast.GenDecl); ok {
				for _, spec := range decl.Specs {
					if spec, ok := spec.(*ast.ValueSpec); ok {
						ids = append(ids, spec.Names...)
					}
				}
			}
		}
		for _, id := range ids {
			if private[id.Name] {
				found = id.Name
			}
		}
		return true
	})
	if found != "" {
		return fmt.Errorf("the generated code has a variable called %s, which would hide the type %s. Rename the type", found, from(found))
	}
	return nil
}

func fieldNames(lists ...*ast.FieldList) []*ast.Ident {
	var ids []*ast.Ident
	for _, l := range lists {
		if l == nil {
			continue
		}
		for _, field := range l.List {
			ids = append(ids, field.Names...)
		}
	}
	return ids
}

// ignored reports whether a file's build constraint is ignore, which go
// build never sets.
func ignored(f *ast.File) bool {
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			if expr, err := constraint.Parse(c.Text); err == nil && expr.String() == "ignore" {
				return true
			}
		}
	}
	return false
}
