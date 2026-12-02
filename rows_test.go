package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestReadRowFunc(t *testing.T) {
	schema := func(parts ...string) string { return strings.Join(parts, "\x00") + "\x00" }
	good := []string{"stream", "users", "lib.Users", "lib.User", "true", "64", "32", "32", "3",
		"ok", "bool", "0", "id", "int64", "8", "name", "string", "16", "2", "NotFound", "a name"}
	f, err := readRowFunc(schema(good...))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.errors, []string{"NotFound", "a name"}) {
		t.Errorf("read the errors %q", f.errors)
	}
	if want := "zigo_stream_users fails=true max=64 held=32 struct{ok bool; id int64; name string}"; f.shape() != want {
		t.Errorf("got %s, want %s", f.shape(), want)
	}
	for _, c := range []struct {
		change int
		to     string
		want   string
	}{
		{1, "", "does not make a Go function's name"},
		{1, "9lives", "does not make a Go function's name"},
		{1, "a b", "does not make a Go function's name"},
		{1, "a.b", "does not make a Go function's name"},
		{5, "x", "malformed"},
		{5, "-1", "malformed"},
		{7, "40", "a row has 40 bytes, but 32 in Go"},
		{8, "0", "malformed"},
		{8, "4", "malformed"},
		{8, "99", "malformed"},
		{10, "complex128", `unknown type "complex128"`},
		{14, "4", "field id is at offset 4, but at 8 in Go"},
		{18, "x", "malformed"},
		{18, "3", "malformed"},
	} {
		parts := append([]string(nil), good...)
		parts[c.change] = c.to
		if _, err := readRowFunc(schema(parts...)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("with part %d %q: %v, want %q", c.change, c.to, err, c.want)
		}
	}
	for n := range len(good) {
		if f, err := readRowFunc(schema(good[:n]...)); err == nil {
			t.Errorf("read %d parts as %s", n, f.shape())
		}
	}
	// Mach-O symbols have no size, so other data can follow it.
	if f, err := readRowFunc(schema(good...) + "other\x00data"); err != nil || len(f.row.fields) != 3 {
		t.Errorf("with other data after it: %v", err)
	}
}

// generateSource generates a library from Zig source in a new Go module, and
// returns its directory.
func generateSource(t *testing.T, source string, o options) (string, error) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":  "module example.com/lib\n\ngo 1.26\n",
		"lib.zig": "const std = @import(\"std\");\nconst zigo = @import(\"zigo\");\n" + source,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if o.optimize == "" {
		o.optimize = "ReleaseSafe"
	}
	return dir, generate(filepath.Join(dir, "lib.zig"), dir, "lib", o, false)
}

// What streams and bulk input do not support must be a clear error, rather
// than wrong code.
func TestRowErrors(t *testing.T) {
	requireZigCompiler(t)
	stream := func(row string) string {
		return "const It = struct { pub fn next(_: *It) ?" + row + " { return null; } };\ncomptime { zigo.stream(\"rows\", It, .{}); }"
	}
	each := func(function string) string {
		return "const T = struct { n: u32 };\n" + function + "\ncomptime { zigo.forEach(\"rows\", f, .{}); }"
	}
	for _, c := range []struct{ source, want string }{
		{stream("u32"), `zigo.stream("rows"): a row must be a struct, not u32`},
		{stream("struct {}"), "a row must have named fields"},
		{stream("struct { u32, u32 }"), "a row must have named fields"},
		{stream("struct { color: u21 }"), `color: u21 is not supported; use an integer of 8, 16, 32 or 64 bits`},
		{stream("struct { x: f16 }"), "x: f16 is not supported; use f32 or f64"},
		{stream("struct { x: ?u32 }"), "x: ?u32 is not supported; use an integer, bool, float, enum or []const u8"},
		{stream("struct { x: *u32 }"), "x: *u32 is not supported"},
		{stream("struct { x: []const u32 }"), "x: []const u32 is not supported"},
		{stream("struct { x: [*:0]const u8 }"), "x: [*:0]const u8 is not supported"},
		{stream("struct { x: enum { a, b } }"), "x: its enum's integer type, u1 is not supported"},
		{stream("struct { x: u32 align(16) }"), "a row cannot need more than 8-byte alignment"},
		{stream("struct { comptime x: u32 = 1 }"), "comptime fields are not supported"},
		{"const It = struct { pub fn next(_: *It) u32 { return 0; } };\ncomptime { zigo.stream(\"rows\", It, .{}); }",
			"next must return an optional row"},
		{"const It = struct { pub fn next(_: It) ?u32 { return 0; } };\ncomptime { zigo.stream(\"rows\", It, .{}); }",
			"next must have one parameter, a *lib.It"},
		{"const It = struct { pub fn next(_: *It) ?struct { x: u8 } { return null; } };\ncomptime { zigo.stream(\"rows\", It, .{ .max_rows = 0 }); }",
			"max_rows must be at least 1"},
		{strings.Replace(stream("struct { x: u8 }"), `"rows"`, `"two words"`, 1), `"two words" does not make a Go function's name`},
		{each("fn f(_: *T) void {}"), "the function must have two parameters, a pointer and a row"},
		{each("fn f(_: T, _: struct { x: u8 }) void {}"), "the first parameter must be a pointer"},
		{each("fn f(_: []T, _: struct { x: u8 }) void {}"), "the first parameter must be a pointer to one item"},
		{each("fn f(_: *T, _: struct { x: u8 }) u32 { return 1; }"), "the function must return void or !void"},
		{each("fn f(_: *T, _: struct { x: []u8 }) void {}"), "x must be a []const u8"},
		{each("fn f(_: *T, _: struct { x: [:0]const u8 }) void {}"), "x must be a []const u8"},
		{stream("struct { x: u8 }") + "\nexport fn rows() void {}", "both become Go function Rows"},
		{"export fn zigo_stream_mine() void {}", "are for zigo.stream and zigo.forEach"},
	} {
		if _, err := generateSource(t, c.source, options{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\ngives %v, want %q", c.source, err, c.want)
		}
	}
}

// Generated code must compile whatever things are called. A row type called
// Lib once got the same name as a variable, zigoLib. Streams always take the
// regular path, since their batches are long.
func TestRowNames(t *testing.T) {
	requireZigCompiler(t)
	const source = `
const Lib = struct { text: []const u8, type: u8, @"two words": u8, _: u8, a_b: u8, aB: u8, A_b: bool };
const RawLib = struct { text: []const u8 };
const Error = struct { n: u8 };
const Panic = struct { n: u8 };
const Seq = struct { iter: u8, zig: []const u8 };
const users = struct { string: []const u8, len: u8 };
fn It(comptime Row: type) type {
    return struct {
        pub fn next(_: *@This()) ?Row { return null; }
        fn each(_: *@This(), _: Row) !void {}
        fn bounded(_: *@This(), _: Row) void {}
    };
}
comptime {
    for (.{ Lib, RawLib, Error, Panic, Seq, users }, 0..) |Row, i| {
        const n = std.fmt.comptimePrint("{d}", .{i});
        zigo.stream("read" ++ n, It(Row), .{});
        zigo.forEach("write" ++ n, It(Row).each, .{ .max_rows = 1 });
    }
    zigo.stream("users", It(users), .{});
    zigo.forEach("bounded", It(Error).bounded, .{ .max_rows = 1 });
}
export fn zig_error() void {}
`
	for _, o := range []options{{}, {mode: "fast"}, {exportPrefix: "zig_", trim: "zig_", fast: []string{"*"}}} {
		dir, err := generateSource(t, source, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, platform := range []string{"linux", "darwin"} {
			cmd := exec.Command("go", "vet", ".")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOOS="+platform, "GOARCH=arm64", "CGO_ENABLED=0", "GOWORK=off")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%+v on %s: %v\n%s", o, platform, err, out)
			}
		}
		data, err := os.ReadFile(filepath.Join(dir, "zigo.go"))
		if err != nil {
			t.Fatal(err)
		}
		checkComments(t, data)
		for _, want := range []string{"func Users(context unsafe.Pointer) iter.Seq[", "func Read0(", "func Write5(", "type zigoRawLib struct"} {
			if !strings.Contains(string(data), want) {
				t.Errorf("%+v: the generated code lacks %q", o, want)
			}
		}
		if n := strings.Count(string(data), "zigoLib.Fast"); n > 1 {
			t.Errorf("%+v: %d fast calls", o, n)
		}
		runtime, err := os.ReadFile(filepath.Join(dir, "__zigo__", "zig", "rows.go"))
		if err != nil || strings.Contains(string(runtime), ".Fast") {
			t.Errorf("%+v: the runtime makes fast calls, or is missing: %v", o, err)
		}
	}
}

// The description of each stream is for zigo only, so it is not in the image.
func TestRowSchemaNotInImage(t *testing.T) {
	requireZigCompiler(t)
	lib, err := buildLibrary(filepath.Join("examples", "streams", "streams.zig"), options{optimize: "ReleaseSafe"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		img := lib.images[tg.String()]
		if len(img.rowFuncs) != 9 {
			t.Errorf("%s: found %d streams and bulk input functions", tg, len(img.rowFuncs))
		}
		if strings.Contains(string(img.data), "stream\x00parse\x00") {
			t.Errorf("%s: the image has a stream's description", tg)
		}
	}
}

func TestAddErrors(t *testing.T) {
	requireZigCompiler(t)
	if _, err := generateSource(t, "export fn f() void {}", options{add: "other.zig"}); err == nil || !strings.Contains(err.Error(), "-add is for projects") {
		t.Errorf("-add with a .zig file: %v", err)
	}
	o := options{optimize: "ReleaseSafe", add: filepath.Join(t.TempDir(), "missing.zig")}
	if _, err := buildLibrary(filepath.Join("examples", "byvalue"), o, false); err == nil || !strings.Contains(err.Error(), "-add: ") {
		t.Errorf("-add with a missing file: %v", err)
	}
}

// A C library, and an added Zig file with a stream of what its functions
// return. On Linux, it runs them too.
func TestAddedFile(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod": "module example.com/lib\n\ngo 1.26\n",
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const module = b.createModule(.{
        .target = b.standardTargetOptions(.{}),
        .optimize = b.standardOptimizeOption(.{}),
        .pic = true,
        .stack_protector = false,
        .sanitize_c = .off,
    });
    module.addCSourceFile(.{ .file = b.path("lib.c") });
    b.installArtifact(b.addLibrary(.{ .name = "lib", .root_module = module }));
}
`,
		"lib.c": "int lib_square(int n) { return n * n; }\nint other(int n) { return n; }\n",
		"added.zig": `const zigo = @import("zigo");
extern fn lib_square(n: c_int) c_int;
const Squares = extern struct {
    n: c_int = 0,
    pub fn next(s: *Squares) !?struct { square: c_int, name: []const u8 } {
        s.n += 1;
        if (s.n == 100) return error.TooLarge;
        if (s.n == 200) @panic("too late");
        return .{ .square = lib_square(s.n), .name = "square" };
    }
};
comptime { zigo.stream("squares", Squares, .{}); }
export fn added() u32 { return 7; }
pub fn squareOf(number: i32) error{Negative}!i32 {
    return if (number < 0) error.Negative else lib_square(number);
}
`,
		"main/main.go": `package main

import (
	"fmt"
	"unsafe"

	"example.com/lib"
)

func main() {
	var n int32
	sum := int32(0)
	for row, err := range lib.Squares(unsafe.Pointer(&n)) {
		if err != nil {
			fmt.Println(sum, err)
		}
		sum += row.Square + int32(len(row.Name))
	}
	fmt.Println(lib.Added(), lib.Square(5))
	fmt.Println(lib.SquareOf(6))
	fmt.Println(lib.SquareOf(-6))
	n = 199
	defer func() { fmt.Println(recover().(*lib.Panic).Message) }()
	for range lib.Squares(unsafe.Pointer(&n)) {
	}
}
`,
	} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args, err := parseArgs([]string{"-export", "lib_", "-trim", "lib_", "-add", filepath.Join(dir, "added.zig"), dir})
	if err != nil {
		t.Fatal(err)
	}
	c := args.jobs[0]
	if err := generate(c.input, dir, "lib", c.options, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "zigo.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "func Other(") {
		t.Error("-export did not leave out the library's other function")
	}
	if !strings.Contains(string(data), "func SquareOf(number int32) (int32, error)") {
		t.Error("the added file's pub function is missing")
	}
	run, env := []string{"vet", "./main"}, []string{"GOOS=linux", "GOARCH=arm64"}
	if runtime.GOOS == "linux" {
		run, env = []string{"run", "./main"}, nil
	}
	cmd := exec.Command("go", run...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// 1² + … + 99², and the length of 99 names.
	if want := "328944 TooLarge\n7 25\n36 <nil>\n0 Negative\ntoo late\n"; runtime.GOOS == "linux" && string(out) != want {
		t.Errorf("got %q, want %q", out, want)
	}
}
