package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeclName(t *testing.T) {
	for _, c := range []struct{ name, trim, want string }{
		{"count", "", "Count"},
		{"_count", "", "count"},
		{"_removerDelete", "", "removerDelete"},
		{"_remover_delete", "", "removerDelete"},
		{"_CreateOptions", "", "createOptions"},
		{"_ct_walk", "ct_", "walk"},
		{"ct_walk", "ct_", "Walk"},
		{"_", "", "Zig_"},
		{"__count", "", "Count"},
	} {
		if got := declName(c.name, c.trim); got != c.want {
			t.Errorf("declName(%q, %q) = %q, want %q", c.name, c.trim, got, c.want)
		}
	}
}

// generateWith generates a library from source, in a package that also has
// files, for one platform.
func generateWith(t *testing.T, source string, files map[string]string, o options) (string, error) {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/lib\n\ngo 1.26\n"
	files["lib.zig"] = "const std = @import(\"std\");\nconst zigo = @import(\"zigo\");\n" + source
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	o.optimize = "ReleaseSafe"
	if o.platforms == nil {
		o.platforms = []target{linuxARM64}
	}
	return dir, generate(filepath.Join(dir, "lib.zig"), dir, "lib", o, false)
}

// Names that would not compile, or would put private types in the public
// API, must be errors when zigo generates the code.
func TestPrivateErrors(t *testing.T) {
	requireZigCompiler(t)
	const t1 = "pub const _T = struct { a: u32 };\n"
	for _, c := range []struct {
		source string
		files  map[string]string
		want   string
	}{
		{"pub fn __f() void {}", nil, "the function __f starts with two underscores"},
		{"pub const __T = struct { a: u32 };\npub fn _f(_: __T) void {}", nil, "the type __T starts with two underscores"},
		{"pub fn _type() void {}", nil, "the function _type would be called type in Go, which is a keyword"},
		{"pub fn _len() void {}", nil, "the function _len would be called len in Go, which would hide Go's own len"},
		{"pub const _String = struct { a: u32 };\npub fn _f(_: _String) void {}", nil, "the type _String would be called string in Go, which would hide Go's own string"},
		{"pub fn _init() void {}", nil, "the function _init would be called init in Go, which Go uses for something else"},
		{"pub fn _zigoThing() void {}", nil, "names that start with zigo are for the generated code"},
		{"pub fn _1f() void {}", nil, `_1f: "_1f" does not make a Go function's name`},
		{"pub fn _f() void {}\npub fn _F() void {}", nil, "both become Go function f"},
		{t1 + "pub fn _t(v: _T) u32 { return v.a; }", nil, "the type _T would be called t in Go, which is a function's name"},
		{t1 + "pub const _t = struct { b: u32 };\npub fn _f(a: _T, b: _t) u32 { return a.a + b.b; }", nil, "would be called t in Go, which is _"},
		{t1 + "pub fn f(v: _T) u32 { return v.a; }", nil,
			"The public function F uses the type t, which is private because the library calls it _T.\nMake both public, or both private"},
		{t1 + "pub fn f(v: *const _T) u32 { return v.a; }", nil, "The public function F uses the type t"},
		{t1 + "pub fn f() ?_T { return null; }", nil, "The public function F uses the type t"},
		{t1 + "pub const U = struct { t: []const _T };\npub fn f(u: U) usize { return u.t.len; }", nil,
			"The field T of the public type U uses the type t"},
		{"pub fn _unsafe(s: []const u32) usize { return s.len; }", nil,
			"zigo.go would declare unsafe, from the Zig function _unsafe, but it imports a package with that name"},
		{"pub const _V = struct { s: []const u8 };\npub fn _f(arena: std.mem.Allocator) ![]const _V { return try arena.alloc(_V, 1); }", nil,
			"the generated code has a variable called v, which would hide the type v, from the Zig type _V. Rename the type"},
		{"pub fn _count() void {}", map[string]string{"other.go": "package lib\n\nfunc count() {}\n"},
			"zigo.go would declare count, from the Zig function _count, but other.go:3 declares it too"},
		{"pub fn count() void {}", map[string]string{"other.go": "package lib\n\ntype Count int\n"},
			"zigo.go would declare Count, from the Zig function count, but other.go:3 declares it too"},
		{"pub fn count() void {}", map[string]string{"other_test.go": "package lib\n\nvar zigoLib int\n"},
			"zigo.go would declare zigoLib, but other_test.go:3 declares it too"},
		{"pub fn count() void {}", map[string]string{"other.go": "package lib\n\nconst zig = 1\n"},
			"other.go:3 declares zig, but zigo.go imports a package with that name"},
		{"pub fn _strings() void {}", map[string]string{"other.go": "package lib\n\nimport \"strings\"\n\nvar _ = strings.Cut\n"},
			"zigo.go would declare strings, from the Zig function _strings, but other.go:3 imports a package with that name"},
	} {
		if c.files == nil {
			c.files = map[string]string{}
		}
		if _, err := generateWith(t, c.source, c.files, options{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\ngives %v, want %q", c.source, err, c.want)
		}
	}
}

// Private functions and types compile with the package's own code, and
// nothing else changes.
func TestPrivate(t *testing.T) {
	requireZigCompiler(t)
	const source = `
pub const Point = struct { x: u32, y: u32 };
pub const _Opts = struct { scale: u32, inner: struct { on: bool }, level: _Level };
pub const _Level = enum(u8) { low, high };
/// Scales p.
pub fn _scale(p: Point, opts: _Opts, level: _Level) Point {
    const by = if (opts.inner.on and level == .high) opts.scale else 1;
    return .{ .x = p.x * by, .y = p.y * by };
}
/// Returns a point.
pub fn _ct_origin() struct { p: Point } { return .{ .p = .{ .x = 0, .y = 0 } }; }
pub fn ct_size() struct { w: u32 } { return .{ .w = 1 }; }
/// Raises level.
pub fn _raise(level: _Level) _Level { _ = level; return .high; }
fn Pair() type { return struct { a: u32 }; }
pub fn _pair() Pair() { return .{ .a = 1 }; }
pub fn pairs() Pair() { return .{ .a = 2 }; }
`
	files := map[string]string{
		"other.go": `package lib

// Ignored by go build, so it does not clash.

// Scale is the package's own.
func Scale(p Point, by uint32) Point {
	return scale(p, opts{Scale: by, Inner: optsInner{On: true}, Level: levelHigh}, levelHigh)
}

// Origin is too.
func Origin() Point { return origin().P }
`,
		"ignored.go":  "//go:build ignore\n\npackage lib\n\nfunc scale() {}\n",
		"lib_test.go": "package lib_test\n\nfunc scale() {}\n",
	}
	dir, err := generateWith(t, source, files, options{trim: "ct_"})
	if err != nil {
		t.Fatal(err)
	}
	code := strings.Join(strings.Fields(vetLibrary(t, dir)), " ")
	for _, want := range []string{
		"type Point struct",
		"// opts is the struct lib._Opts.", "type opts struct { Scale uint32 Inner optsInner Level level }",
		"type optsInner struct { On bool }",
		"// level is the enum lib._Level. type level uint8", "levelLow level = 0", "levelHigh level = 1",
		// A parameter must not hide a type.
		"// scale scales p. func scale(p Point, opts_ opts, level_ level) Point {",
		"// origin returns a point. func origin() originResult {",
		"type originResult struct { P Point }",
		"func Size() SizeResult {", "type SizeResult struct",
		"// raise raises level. func raise(level_ level) level {",
		// A type that a public function uses is public.
		"func pair() PairsResult {", "func Pairs() PairsResult {", "type PairsResult struct { A uint32 }",
	} {
		if !strings.Contains(code, want) {
			t.Errorf("the generated code lacks %q", want)
		}
	}
}
