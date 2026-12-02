package words

import (
	"go/ast"
	"go/parser"
	"go/token"
	"runtime"
	"slices"
	"testing"
)

func requireZig(t *testing.T) {
	t.Helper()
	if !zigoLib.Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func TestCount(t *testing.T) {
	requireZig(t)
	const text = "one 22 three 4444\nfive\n\nsix seven"
	for _, c := range []struct {
		name string
		got  Counts
		want Counts
	}{
		{"Count", Count(text, 0), Counts{Words: 7, Numbers: 2, Longest: 5}},
		{"Count with a limit", Count(text, 4), Counts{Words: 5, Numbers: 2, Longest: 4}},
		{"CountLines", CountLines(text), Counts{Words: 3, Longest: 17}},
		{"CountMost of words", CountMost(text), Counts{Words: 7, Numbers: 2, Longest: 5}},
		{"CountMost of lines", CountMost("a b\nc\nd\ne"), Counts{Words: 4, Longest: 3}},
	} {
		if c.got != c.want {
			t.Errorf("%s = %+v, want %+v", c.name, c.got, c.want)
		}
	}
	if Version() != 1 {
		t.Errorf("Version() = %d, want 1", Version())
	}
}

// Only what words.zig does not mark private is in the package's API.
func TestPublic(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "zigo.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var public, private []string
	for name, obj := range declared(f) {
		if obj {
			public = append(public, name)
		} else {
			private = append(private, name)
		}
	}
	slices.Sort(public)
	slices.Sort(private)
	if want := []string{"Counts", "Panic", "Version"}; !slices.Equal(public, want) {
		t.Errorf("zigo.go's public names are %q, want %q", public, want)
	}
	if want := []string{"bestMode", "count", "mode", "modeLines", "modeWords", "options", "optionsLimit", "zigoLib"}; !slices.Equal(private, want) {
		t.Errorf("zigo.go's private names are %q, want %q", private, want)
	}
}

// declared returns a file's names at package level, and whether each is
// exported.
func declared(f *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, decl := range f.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			names[decl.Name.Name] = decl.Name.IsExported()
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					names[spec.Name.Name] = spec.Name.IsExported()
				case *ast.ValueSpec:
					for _, id := range spec.Names {
						names[id.Name] = id.IsExported()
					}
				}
			}
		}
	}
	return names
}
