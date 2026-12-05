package main

import (
	"strings"
	"testing"
)

// Parameters that are []const u8, or zigo.String in an exported function,
// take a string or a []byte. Nothing else that is text in Zig does: results
// are copied, and fields, slices of text and optional text are converted.
func TestTextParameters(t *testing.T) {
	requireZigCompiler(t)
	const source = `
pub const Record = struct { name: []const u8, tags: []const []const u8, note: ?[]const u8 };
/// A type called T, which type parameters must not hide.
pub const T = struct { a: u32 };
pub fn count(text: []const u8, c: u8) usize { return std.mem.count(u8, text, &.{c}); }
pub fn join(a: []const u8, b: []const u8, out: []u8) usize { _ = a; _ = b; return out.len; }
/// A type with the name that a type parameter would have.
pub const TDst = struct { a: u32 };
pub fn copy(src: []const u8, dst: []const u8, d: TDst) usize { return src.len + dst.len + d.a; }
pub fn keywords(@"type": []const u8, @"func": []const u8) usize { return @"type".len + @"func".len; }
pub fn shadow(TA: u32, a: []const u8, b: []const u8) usize { return TA + a.len + b.len; }
pub fn withT(t: T, text: []const u8) u32 { return t.a + @as(u32, @intCast(text.len)); }
pub fn name(r: Record) []const u8 { return r.name; }
pub fn names(list: []const []const u8) usize { return list.len; }
pub fn maybe(text: ?[]const u8) bool { return text != null; }
pub fn makeRecord(text: []const u8) Record { return .{ .name = text, .tags = &.{}, .note = null }; }
pub fn path(p: [:0]const u8) usize { return p.len; }
pub fn ends(p: [:7]const u32) usize { return p.len; }
export fn c_len(s: zigo.String) usize { return s.len; }
const Row = struct { id: u32, text: []const u8 };
const Rows = struct {
    n: u32,
    pub fn next(r: *Rows) ?Row { if (r.n == 0) return null; r.n -= 1; return .{ .id = r.n, .text = "x" }; }
    fn add(r: *Rows, row: Row) void { r.n += row.id; }
};
comptime {
    zigo.stream("rows", Rows, .{});
    zigo.forEach("add_rows", Rows.add, .{});
}
`
	dir, err := generateWith(t, source, map[string]string{}, options{})
	if err != nil {
		t.Fatal(err)
	}
	code := strings.Join(strings.Fields(vetLibrary(t, dir)), " ")
	for _, want := range []string{
		"func Count[T_ ~string | ~[]byte](text T_, c uint8) uint {",
		// Several are named after their parameters.
		"func Join[TA, TB ~string | ~[]byte](a TA, b TB, out []byte) uint {",
		"func Copy[TSrc, TDst_ ~string | ~[]byte](src TSrc, dst TDst_, d TDst) uint {",
		"func Keywords[TType, TFunc ~string | ~[]byte](type_ TType, func_ TFunc) uint {",
		"func Shadow[TA_, TB ~string | ~[]byte](TA uint32, a TA_, b TB) uint {",
		"func WithT[T_ ~string | ~[]byte](t T, text T_) uint32 {",
		"func CLen[T_ ~string | ~[]byte](s T_) uint {",
		// Results, fields, slices of text and optional text stay as they are.
		"type Record struct { Name string Tags []string Note *string }",
		"func Name(r Record) string {",
		"func Names(list []string) uint {",
		"func Maybe(text *string) bool {",
		"func MakeRecord[T_ ~string | ~[]byte](text T_) Record {",
		"type Row struct { Id uint32 Text string }",
		"func Rows(context unsafe.Pointer) iter.Seq[Row] {",
		"func AddRows(context unsafe.Pointer, rows iter.Seq[Row]) {",
		// Text that must end with a sentinel, which Go's does not.
		"path: parameter 1: [:0]const u8 is not supported, because Go's strings and slices do not end with a 0. Take a []const u8, and make a copy that ends with one in Zig, such as with std.posix.toPosixPath or allocator.dupeSentinel",
		"ends: parameter 1: [:7]const u32 is not supported, because Go's slices do not end with a sentinel. Take a slice without one",
	} {
		if !strings.Contains(code, want) {
			t.Errorf("the generated code lacks %q", want)
		}
	}
}
