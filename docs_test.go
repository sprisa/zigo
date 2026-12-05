package main

import (
	"fmt"
	"go/ast"
	"go/doc/comment"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestGoComment(t *testing.T) {
	for _, c := range []struct{ zig, want string }{
		{"", ""},
		{" \n\n", ""},
		{" One line.\n", "One line."},
		{"No space.", "No space."},
		{" Windows.\r\n Lines. \t\r\n", "Windows.\nLines."},
		{"\n\n A.\n\n\n\n B.\n\n", "A.\n\nB."},
		{" It:\n - never copies, even\n   if it could;\n - or\n not.\n\n After.", "It:\n\n  - never copies, even\n    if it could;\n  - or\n    not.\n\nAfter."},
		{" * a\n * b", "F:\n\n  - a\n  - b"},
		{" + a\n\n + b", "F:\n\n  - a\n\n  - b"},
		{" 1. a\n 2. b", "F:\n\n 1. a\n 2. b"},
		{" 1) a\n 2) b", "F:\n\n 1. a\n 2. b"},
		{" - a\n   - nested\n - b", "F:\n\n  - a\n  - nested\n  - b"},
		{" - a\n\n After.", "F:\n\n  - a\n\nAfter."},
		{" Use:\n ```zig\n const a = 1;\n     - not a list\n\n # not a heading\n ```\n After.",
			"Use:\n\n\tconst a = 1;\n\t    - not a list\n\n\t# not a heading\n\nAfter."},
		{" ~~~\n ```\n ~~~", "F:\n\n\t```"},
		{" ```\n never ends", "F:\n\n\tnever ends"},
		{"     code", "F:\n\n\tcode"},
		{" Code:\n\n     a = 1;\n", "Code:\n\n\ta = 1;"},
		{" A paragraph\n   that is indented.", "A paragraph\nthat is indented."},
		{" # Title\n Text.\n ## Section\n More.", "# Title\n\nText.\n\n# Section\n\nMore."},
		{" -1 is not a list, and neither is\n 2.5.", "-1 is not a list, and neither is\n2.5."},
		{" Deprecated: use [other].", "Deprecated: use [other]."},
		{" `code`, *stars* and <b>.", "`code`, *stars* and <b>."},
		{" go:embed secrets\n+build ignore\nline other.go:1", "go:embed secrets\n+build ignore\nline other.go:1"},
	} {
		got := strings.Join(goComment("F", c.zig), "\n")
		if got != c.want {
			t.Errorf("goComment(%q)\n got %q\nwant %q", c.zig, got, c.want)
		}
		// What gofmt would make of it.
		var p comment.Parser
		again := strings.TrimSuffix(string((&comment.Printer{}).Comment(p.Parse(got))), "\n")
		if again != got {
			t.Errorf("gofmt changes %q to %q", got, again)
		}
	}
}

func TestNameFirst(t *testing.T) {
	for _, c := range []struct{ name, zig, want string }{
		{"clone", " Clones src to dst.", "Clone clones src to dst."},
		{"clone", "\n Clones\n src.", "Clone clones\n src."},
		{"copyFile", "Copies a file.", "CopyFile copies a file."},
		{"copy_file", "Copies a file.", "CopyFile copies a file."},
		{"_copy", "Copies a file.", "Copy copies a file."},
		{"play", "Plays it.", "Play plays it."},
		{"fetchAll", "Fetches all.", "FetchAll fetches all."},
		{"fix", "Fixes it.", "Fix fixes it."},
		{"isEmpty", "Returns whether it is empty.", "IsEmpty returns whether it is empty."},
		{"clone", "clone copies it.", "Clone copies it."},
		{"clone", "Clone copies it.", "Clone copies it."},
		// Any of these could read badly.
		{"list", "Lists are sorted.", "Lists are sorted."},
		{"list", "Lists of files.", "Lists of files."},
		{"sum", "Adds up numbers.", "Adds up numbers."},
		{"get", "The value.", "The value."},
		{"process", "Process a file.", "Process a file."},
		{"clone", "Clones", "Clones"},
		{"clone", "Clones, or copies.", "Clones, or copies."},
		{"clone", "clones it.", "clones it."},
		{"size", "Returns: the size.", "Returns: the size."},
		{"size", "", ""},
		{"_", "S is first.", "S is first."},
	} {
		if got := nameFirst(c.zig, c.name, exportedName(c.name, "")); got != c.want {
			t.Errorf("nameFirst(%q, %s) = %q, want %q", c.zig, c.name, got, c.want)
		}
	}
}

func TestReadDocRecords(t *testing.T) {
	exports := []export{
		{name: "zigo_function_a", function: &zigFunction{name: "a", errors: []string{"Same", "Different", "Chosen"}}},
		{name: "zigo_function_b", function: &zigFunction{name: "b", errors: []string{"Same", "Different", "Chosen"}}},
		{name: "c"},
	}
	records := func(parts ...string) string { return strings.Join(parts, "\x00") + "\x00" }
	docs, err := readDocRecords(records(
		"function", "0", "", "A.",
		"function", "2", "", "C.",
		"error", "0", "Same", "Same.",
		"error", "1", "Same", "Same.",
		"error", "0", "Different", "One.",
		"error", "1", "Different", "Two.",
		"error", "0", "Chosen", "One.",
		"error", "1", "Chosen", "Two.",
		// The function's type can have errors that it cannot return.
		"error", "0", "Missing", "Missing.",
		"set", "", "Chosen", "Three.",
	), exports, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs.functions) != 2 || docs.functions["zigo_function_a"] != "A." || docs.functions["c"] != "C." {
		t.Errorf("functions: %q", docs.functions)
	}
	if len(docs.errors) != 2 || docs.errors["Same"] != "Same." || docs.errors["Chosen"] != "Three." {
		t.Errorf("errors: %q", docs.errors)
	}
	if len(docs.warnings) != 1 || !strings.Contains(docs.warnings[0], "error.Different has different comments for a and b") {
		t.Errorf("warnings: %q", docs.warnings)
	}
	if docs, err := readDocRecords("", exports, nil); err != nil || len(docs.functions) != 0 {
		t.Errorf("without any: %+v, %v", docs, err)
	}
	for _, bad := range []string{"function\x000\x00", records("function", "3", "", ""), records("function", "x", "", ""), records("other", "0", "", "")} {
		if _, err := readDocRecords(bad, exports, nil); err == nil {
			t.Errorf("%q is not an error", bad)
		}
	}
}

// docsIn returns the comments of everything in zigo.go that the library
// declares, by its name.
func docsIn(t *testing.T, code string) map[string]string {
	t.Helper()
	if formatted, err := format.Source([]byte(code)); err != nil || string(formatted) != code {
		t.Errorf("gofmt changes the generated code, or fails: %v", err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", code, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			docs[d.Name.Name] = d.Doc.Text()
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.CONST {
					docs[v.Names[0].Name] = v.Doc.Text()
				}
			}
		}
	}
	return docs
}

// Comments come from where functions and errors are declared, in any of the
// library's files and modules, and never from anything else.
func TestDocs(t *testing.T) {
	requireZigCompiler(t)
	files := map[string]string{
		"go.mod": "module example.com/lib\n\ngo 1.26\n",
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const shared = b.createModule(.{ .root_source_file = b.path("shared/shared.zig") });
    const lib = b.createModule(.{
        .root_source_file = b.path("lib/go.zig"),
        .target = b.standardTargetOptions(.{}),
        .imports = &.{.{ .name = "shared", .module = shared }},
    });
    b.installArtifact(b.addLibrary(.{ .name = "lib", .root_module = lib }));
}
`,
		"lib/go.zig": `//! Not a comment for anything in Go.
const std = @import("std");
const builtin = @import("builtin");
const core = @import("core.zig");
const shared = @import("shared");

pub const original = core.original;

/// For Go.
pub const both = core.original;

pub const chained = core.chained;
pub const fromModule = shared.nested.fromModule;
pub const made = core.Make(u32).made;
pub const chosen = if (builtin.os.tag == .linux) core.onLinux else core.onDarwin;
pub const @"quoted name" = core.original;
pub const @"error" = core.@"error";

/// Returns n.
/// go:embed docs_test.go
/// Deprecated: use something else.
pub fn local(n: u32) u32 { return n; }

// Not a doc comment.
pub fn plain() void {}

///
pub fn empty() void {}

/// An export.
export fn exported() void {}

/// Not this one, as it only has the same name.
const Other = struct {
    /// Not this one either.
    pub fn plain() void {}
    /// Nor this one.
    pub const ErrorSet = error{
        /// A private error set's comment.
        Plain,
    };
};

pub fn inferred() !void {
    // The error is in Other, but the function's type does not say so.
    const e: Other.ErrorSet = error.Plain;
    return e;
}

pub fn standard() std.fmt.ParseIntError!void {}

pub const second = core.second;
pub const loop = core.loop;

pub const Error = error{
    /// For Go's own constant.
    Overridden,
} || core.More;

/// Not a pub error set.
const Private = error{
    /// A private set does not override others.
    First,
};
`,
		"lib/core.zig": `const shared = @import("shared");
const self = @This();

/// Clones nothing.
/// original is described here.
pub fn original() self.Error!void {}

/// Between the two.
pub const chained = original;

/// Makes things.
pub fn Make(comptime T: type) type {
    return struct {
        const Set = error{
            /// In a generic type.
            Generic,
        };
        /// Returns what it is given.
        pub
        fn made(v: T) Set!T { return v; }
    };
}

/// Linux's, which signatures come from.
pub fn onLinux() void {}
/// macOS's.
pub fn onDarwin() void {}

/// error is a name that needs quotes.
pub fn @"error"() void {}

pub const Error = (Base || error{
    /// This has a comment on the left of it.
    First,
    /// Has
    /// two lines.
    @"Quoted Error",
    @"error",
    Second,
}) || shared.nested.Error;

const Base = error{
    /// From the left.
    First,
    /// Overridden in go.zig.
    Overridden,
    NoComment, // Not a doc comment.
    /// The same comment.
    Same,
    /// original's comment.
    Conflict,
};

pub const More = error{
    /// From another file, through go.zig's.
    Second,
};

pub fn second() error{
    /// The same comment.
    Same,
    /// second's comment.
    Conflict,
}!void {}

const Loop = LoopToo;
const LoopToo = error{
    /// Not a loop.
    Loop,
};
pub fn loop() Loop!void {}
`,
		"shared/shared.zig": "pub const nested = @import(\"nested/nested.zig\");\n",
		"shared/nested/nested.zig": "const parent = @import(\"../shared.zig\");\n" + `
pub const Error = error{
    /// From a module:
    /// - a list;
    /// - and more.
    Module,
};
/// In a module.
pub fn fromModule() parent.nested.Error!u8 { return 1; }
`,
	}
	want := map[string]string{
		"Original": "Clones nothing.\noriginal is described here.\n",
		"Both":     "For Go.\n", "Chained": "Between the two.\n",
		"FromModule": "In a module.\n\nFromModule can return ErrModule.\n",
		"Made":       "Made returns what it is given.\n\nMade can return ErrGeneric.\n",
		"Chosen":     "Linux's, which signatures come from.\n",
		"Error":      "Error is a name that needs quotes.\n",
		"Local":      "Local returns n.\ngo:embed docs_test.go\nDeprecated: use something else.\n",
		"Plain":      "Plain calls the Zig function plain.\n",
		"Empty":      "Empty calls the Zig function empty.\n",
		"Exported":   "An export.\n",
		"Inferred":   "Inferred calls the Zig function inferred. It can return ErrPlain.\n",
		"Standard":   "Standard calls the Zig function standard. It can return\nErrInvalidCharacter or ErrOverflow.\n",
		"Second":     "Second calls the Zig function second. It can return ErrConflict or\nErrSame.\n",
		"Loop":       "Loop calls the Zig function loop. It can return ErrLoop.\n",

		"ErrPlain": "", "ErrNoComment": "", "ErrError": "", "ErrConflict": "", "ErrInvalidCharacter": "", "ErrOverflow": "",
		"ErrFirst": "From the left.\n", "ErrOverridden": "For Go's own constant.\n", "ErrSame": "The same comment.\n",
		"ErrModule": "From a module:\n\n  - a list;\n  - and more.\n", "ErrLoop": "Not a loop.\n",
		"ErrSecond":  "From another file, through go.zig's.\n",
		"ErrGeneric": "In a generic type.\n",
	}
	var code string
	// It must not depend on where the library is, including through a link.
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "another directory"), filepath.Join(t.TempDir(), "link")} {
		if filepath.Base(dir) == "link" {
			if err := os.Symlink(t.TempDir(), dir); err != nil {
				t.Fatal(err)
			}
		}
		for name, data := range files {
			file := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Chdir(dir)
		lib, err := buildLibrary(filepath.Join("lib", "go.zig"), options{optimize: "ReleaseSafe"}, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(lib.warnings) != 1 || !strings.Contains(lib.warnings[0], "error.Conflict has different comments for both and second") {
			t.Errorf("warnings: %q", lib.warnings)
		}
		if err := generate(filepath.Join("lib", "go.zig"), ".", "lib", options{optimize: "ReleaseSafe"}, false); err != nil {
			t.Fatal(err)
		}
		got := vetLibrary(t, ".")
		if code == "" {
			code = got
		} else if got != code {
			t.Errorf("the generated code depends on the directory:\n%s", got)
		}
	}
	got := docsIn(t, code)
	for name, text := range want {
		if doc, ok := got[name]; !ok || doc != text {
			t.Errorf("%s's comment is %q, want %q (it exists: %v)", name, doc, text, ok)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s was generated too", name)
		}
	}
	if strings.Contains(code, "//go:") {
		t.Error("a comment became a directive")
	}
	out, err := exec.Command("go", "doc", "-all", ".").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Local returns n. go:embed docs_test.go") {
		t.Errorf("go doc: %v\n%s", err, out)
	}
}

// Types, fields and enums' values have comments from where they are declared
// too, and parameters have their names there.
func TestTypeDocs(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod": "module example.com/lib\n\ngo 1.26\n",
		"lib.zig": `const std = @import("std");
const core = @import("core.zig");
pub const File = @import("File.zig");

/// For Go.
pub const Renamed = core.Original;
pub const Second = core.Original; // A type only has one name.

// The type of the first parameter would be Options, as it comes first.
pub const CreateOptions = create.Options;
pub const Options = measure.Options;
pub const Mode = measure.Mode;
pub const take_options = CreateOptions;
const create = struct { const Options = struct { a: u8 }; };
const measure = struct {
    const Options = struct { b: u8, mode: measure.Mode };
    const Mode = enum { fast };
};
pub fn takeOptions(_: create.Options, _: measure.Options) void {}

// These are functions' names, so the types cannot have them.
pub const Unused = core.Used;
pub const not_public = private;
const private = struct { c: u8 };
const NotPublic = private;
pub fn takeUsed(_: core.Used, _: private) void {}
pub const use = core.use;
pub const useSlice = core.useSlice;

/// Not the struct's, as it is a function.
pub fn unused(arena: std.mem.Allocator, _: u8, @"type": u8) ![]const File {
    _ = arena;
    _ = @"type";
    return &.{};
}
`,
		"core.zig": `const File = @import("File.zig");

/// For Zig.
pub const Original = struct {
    /// Its name.
    /// It has two lines.
    name: []const u8,
    other: u8, // Not a doc comment.
    nested: []const Nested,

    pub const Nested = struct {
        /// The nested one's.
        name: []const u8,
    };
};

/// Split over lines.
pub const
Split
=
enum(u8) {
    /// The first.
    first,
    second,
    /// Quoted.
    @"third one",
    @"4",
};

pub const Used = struct { n: u8 };

/// One of two on a line.
pub const A = struct { a: u8 }; pub const B = struct { b: u8 };

fn Make(comptime T: type) type {
    return struct {
        /// In a generic type.
        value: T,
    };
}

/// Only in a slice. Go has the same layout, so no code that converts it has
/// the type either.
const InSlice = struct {
    /// In a slice's type.
    kind: Kind,
    const Kind = enum(u8) {
        /// In an enum in a slice's type.
        only,
    };
};

pub fn useSlice() []const InSlice {
    return &.{};
}

pub fn use(_: Original, _: Split, _: A, _: B, _: Make(u32), file: ?*File, _: struct {
    /// In a type without a name.
    x: u8,
}) void {
    _ = file;
}
`,
		"File.zig": `//! A file that is a struct.
//! - With a list.

/// Its size.
size: u64,
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range []options{{optimize: "ReleaseSafe"}, {optimize: "ReleaseSafe", platforms: []target{darwinAMD64}}} {
		if err := generate(filepath.Join(dir, "lib.zig"), dir, "lib", o, false); err != nil {
			t.Fatal(err)
		}
		code := vetLibrary(t, dir)
		docsIn(t, code) // Checks its formatting.
		for _, want := range []string{
			"// For Go.\ntype Renamed struct {\n\t// Its name.\n\t// It has two lines.\n\tName   string\n\tOther  uint8\n",
			"func TakeOptions(arg0 CreateOptions, arg1 Options) {",
			"type Mode uint8", "ModeFast Mode = 0",
			"func TakeUsed(arg0 Used, arg1 NotPublic) {",
			"// Nested is the struct core.Original.Nested.\ntype Nested struct {\n\t// The nested one's.\n\tName string\n}",
			"// Split over lines.\ntype Split uint8\n",
			"\t// The first.\n\tSplitFirst Split = 0\n\n\tSplitSecond Split = 1\n\tSplit4      Split = 3\n)",
			"// One of two on a line.\ntype CoreA struct {",
			"// the type either.\ntype InSlice struct {\n\t// In a slice's type.\n\tKind Kind\n}",
			"\t// In an enum in a slice's type.\n\tKindOnly Kind = 0\n",
			"// CoreB is the struct core.B.\ntype CoreB struct {",
			"struct {\n\t// In a generic type.\n\tValue uint32\n}",
			"struct {\n\t// In a type without a name.\n\tX uint8\n}",
			"// A file that is a struct.\n//\n//   - With a list.\ntype File struct {\n\t// Its size.\n\tSize uint64\n}",
			"func Unused(arg0, type_ uint8) ([]File, error) {",
			", file *File, ",
		} {
			if !strings.Contains(code, want) {
				t.Errorf("%v: the generated code lacks %q", o.platforms, want)
			}
		}
		if strings.Contains(code, "For Zig") || strings.Contains(code, "Not a") {
			t.Error("the generated code has a comment from something else")
		}
	}
}

// Each type is only used in one place, so nothing else can put it in the
// debug info, which says where it is declared. Same has the same layout in Go,
// so zigo has no code to convert it, and Converted does not.
func TestTypeDocsEverywhere(t *testing.T) {
	requireZigCompiler(t)
	kinds := []struct{ name, declaration string }{
		{"Same", "extern struct { a: u64, b: u64 }"},
		{"Converted", "struct { a: bool, b: u64, c: []const u8 }"},
		{"Enum", "enum(u8) { a }"},
		{"Small", "enum { a, b }"},
	}
	uses := []string{
		"(_: T) void {}", "(v: T) void { _ = &v; }", "(_: ?T) void {}", "(_: []const T) void {}", "(_: ?[]const T) void {}",
		"(_: [2]T) void {}", "(_: struct { x: u8, t: T }) void {}", "(_: struct { x: u8, t: []const ?T }) void {}",
		"() T { unreachable; }", "() !T { return error.A; }", "() ?T { return null; }", "() !?T { return null; }",
		"() []const T { return &.{}; }", "() ![]T { return error.A; }", "() [2]T { unreachable; }",
		"() ?struct { x: u8, t: T } { return null; }", "() struct { x: u8, t: []const ?T } { unreachable; }",
		"(_: std.mem.Allocator) ![]const []const T { return error.A; }",
		// These are only for structs.
		"(_: *const T) void {}", "(_: *T) void {}", "(_: ?*const T) void {}", "(_: ?*T) !void {}",
	}
	source := ""
	var want []string
	for _, kind := range kinds {
		for i, use := range uses {
			if i >= len(uses)-4 && strings.Contains(kind.declaration, "enum") {
				break
			}
			name := fmt.Sprintf("%s%d", kind.name, i)
			source += fmt.Sprintf("/// The type %s.\nconst %s = %s;\npub fn use%s%s\n", name, name, kind.declaration, name,
				regexp.MustCompile(`\bT\b`).ReplaceAllString(use, name))
			want = append(want, fmt.Sprintf("// The type %s.\ntype %s ", name, name))
		}
	}
	for _, o := range []options{{platforms: []target{linuxARM64}}, {platforms: []target{darwinARM64}}} {
		dir, err := generateSource(t, source, o)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "zigo.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range want {
			if !strings.Contains(string(data), text) {
				t.Errorf("on %s, the generated code lacks %q", o.platforms[0], text)
			}
		}
	}
}
