package main

import (
	"encoding/binary"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Regression test: zigo once kept one function for each address, so all but
// one of a function's names had no parameters.
func TestSharedAddress(t *testing.T) {
	lib, err := buildSource(t, `fn add(a: u64, b: u32) callconv(.c) u64 { return a +% b; }
		comptime {
			@export(&add, .{ .name = "first" });
			@export(&add, .{ .name = "second" });
			@export(&add, .{ .name = "third" });
		}`, options{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range lib.exports {
		got = append(got, e.describe())
	}
	want := []string{"first(a uint64, b uint32) uint64", "second(a uint64, b uint32) uint64", "third(a uint64, b uint32) uint64"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Functions that zigo cannot call correctly are skipped, with the reason,
// and no others are.
func TestSkipped(t *testing.T) {
	requireZigCompiler(t)
	dir := filepath.Join("tests", "byvalue")
	cmd, err := parseArgs(generateArgs(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	c := cmd.jobs[0]
	lib, err := buildLibrary(dir, c.options, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"skip_aligned":       "aligned to 16 bytes, rather than 8",
		"skip_aligned_field": "aligned to 16 bytes",
		"skip_bits":          "its field a is a bit-field",
		"skip_int128":        "integer type __int128 of 16 bytes is not supported; use an integer of 8, 16, 32 or 64 bits",
		"skip_long_double":   "long double of 16 bytes",
		"skip_packed":        "its field b is at byte 1, rather than 4",
		// Only amd64's build shows this one.
		"skip_platform":      "different on linux/amd64",
		"skip_pointer_union": "garbage collector would not see the pointer in its field p",
		"skip_va_list":       "va_list",
		"skip_vector":        "not supported",
		"skip_vector_struct": "SIMD vectors are not supported",
	}
	for _, typ := range []string{"Big", "D4", "Deep", "F5", "I3", "Large", "Mixed"} {
		want["zig_echo_"+typ], want["zig_late_"+typ] = errHiddenResult, errHiddenResult
	}
	for _, s := range lib.skips {
		if reason, ok := want[s.name]; !ok || !strings.Contains(s.reason, reason) {
			t.Errorf("%s was skipped because: %s\nwant %q", s.name, s.reason, reason)
		}
		checkSuggestion(t, s.name, s.reason)
		delete(want, s.name)
	}
	for name := range want {
		t.Errorf("%s was not skipped", name)
	}
}

// Regression test: Zig's debug info says that functions whose results are
// in memory return nothing, so zigo once called them without saying where
// to write, and they wrote anywhere. That did not need by-value parameters.
func TestHiddenResult(t *testing.T) {
	lib, err := buildSource(t, `const Big = extern struct { a: [5]u64 };
		extern fn other(n: u64) void;
		var global: Big = undefined;
		noinline fn make(n: u64) callconv(.c) Big { return .{ .a = @splat(n) }; }
		export fn direct(n: u64) Big { return .{ .a = @splat(n) }; }
		export fn forwards(n: u64) Big { return make(n); }
		export fn one(n: u64) Big { if (n == 0) return global; return .{ .a = @splat(n) }; }
		export fn fills(out: *Big, n: u64) void { out.* = make(n); }
		export fn nothing() void {}
		export fn stores(n: u64) void { global = make(n); }
		export fn spins(p: *u64) void { while (@cmpxchgWeak(u64, p, 0, 1, .seq_cst, .seq_cst) != null) {} }
		export fn floats(p: *[4]f64, x: f64) void { for (p) |*v| v.* = @sqrt(v.* * x); }
		export fn small(n: u32) extern struct { a: u32, b: u32 } { return .{ .a = n, .b = n }; }`,
		options{optimize: "ReleaseFast"})
	if err != nil {
		t.Fatal(err)
	}
	var exports, skips []string
	for _, e := range lib.exports {
		exports = append(exports, e.name)
	}
	for _, s := range lib.skips {
		if s.reason != errHiddenResult {
			t.Errorf("%s was skipped because: %s", s.name, s.reason)
		}
		skips = append(skips, s.name)
	}
	if want := []string{"fills", "floats", "nothing", "small", "spins", "stores"}; !slices.Equal(exports, want) {
		t.Errorf("zigo can call %q, want %q", exports, want)
	}
	if want := []string{"direct", "forwards", "one"}; !slices.Equal(skips, want) {
		t.Errorf("zigo skipped %q, want %q", skips, want)
	}
}

func TestUsesX8(t *testing.T) {
	for _, c := range []struct {
		name          string
		word          uint32
		reads, writes bool
	}{
		{"mov x9, x8", 0xaa0803e9, true, false},
		{"mov x8, x9", 0xaa0903e8, false, true},
		{"mov w8, #1", 0x52800028, false, true},
		{"movk x8, #1", 0xf2800028, true, true},
		{"str x8, [sp, #32]", 0xf90013e8, true, false},
		{"stp x8, x9, [sp]", 0xa90027e8, true, false},
		{"ldr x8, [x8]", 0xf9400108, true, true},
		{"ldr x0, [x8]", 0xf9400100, true, false},
		{"ldr x8, [sp]", 0xf94003e8, false, true},
		{"ldp x0, x8, [sp]", 0xa94023e0, false, true},
		{"stp q0, q1, [x8]", 0xad000500, true, false},
		{"stxr w8, x9, [x10]", 0xc8087d49, false, true},
		{"cmp x8, x9", 0xeb09011f, true, false},
		{"cbz x8, .", 0xb4000008, true, false},
		{"add x0, x1, x8, lsl #3", 0x8b080c20, true, false},
		{"add x0, x1, #8", 0x91002020, false, false},
		{"stp x29, x30, [sp, #-16]!", 0xa9bf7bfd, false, false},
		{"ret", 0xd65f03c0, false, false},
	} {
		code := binary.LittleEndian.AppendUint32(nil, c.word)
		if reads, writes := usesX8(code); reads != c.reads || writes != c.writes {
			t.Errorf("%s: reads %v, writes %v, want %v and %v", c.name, reads, writes, c.reads, c.writes)
		}
	}
}

func TestNameTypes(t *testing.T) {
	integer := &cType{scalar: goType{kind: kindInt, name: "int32", size: 4}, size: 4, align: 4}
	float := &cType{scalar: goType{kind: kindFloat, name: "float32", size: 4}, size: 4, align: 4}
	structOf := func(name string, fields ...cField) *cType {
		return &cType{kind: cStruct, name: name, fields: fields, size: 8, align: 4}
	}
	fields := []cField{{name: "x", typ: integer}, {name: "y", typ: integer}}
	arg := func(name string, typ *cType) param {
		return param{name: name, typ: goType{kind: kindStruct, ctype: typ}}
	}
	exports := []export{
		{name: "lib_one", params: []param{
			arg("a", structOf("lib_point", fields...)),
			arg("b", structOf("a.Point", cField{name: "x", typ: float})), // Another Point.
			arg("c", structOf("a.b.C", fields...)),                       // Too short.
			arg("d", structOf("a.Two", fields...)),                       // A function's name.
			arg("new_value", structOf("Generic(u8).C__struct_12", cField{name: "in", typ: structOf("", fields...)})),
		}},
		{name: "lib_two", params: []param{arg("a", structOf("lib_point", fields...))},
			result: &goType{kind: kindStruct, ctype: structOf("", cField{name: "x", typ: float}, cField{name: "X", typ: float}, cField{typ: float})}},
	}
	types, err := nameTypes(exports, nil, "lib_")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, typ := range types {
		got = append(got, typ.goName)
	}
	if want := []string{"Point", "APoint", "BC", "ATwo", "OneNewValue", "OneNewValueIn", "TwoResult"}; !slices.Equal(got, want) {
		t.Errorf("the types are named %q, want %q", got, want)
	}
	if a, b := exports[0].params[0].typ.name, exports[1].params[0].typ.name; a != "Point" || b != "Point" {
		t.Errorf("one type is named %q and %q", a, b)
	}
	if got := types[6].goFields(); !slices.Equal(got, []string{"X", "Field1", "Field2"}) {
		t.Errorf("the fields are named %q", got)
	}
}
