//! An example of normal Zig functions. Each pub fn here becomes a Go function,
//! with Go's types, results and errors. Nothing needs to import zigo.
const std = @import("std");
const tree = @import("tree.zig");

/// From another file.
pub const clone = tree.clone;

/// Adds up the numbers in text, which are separated by commas.
pub fn sum(text: []const u8) !i64 {
    var total: i64 = 0;
    var parts = std.mem.splitScalar(u8, text, ',');
    while (parts.next()) |part| total = try std.math.add(i64, total, try std.fmt.parseInt(i64, part, 10));
    return total;
}

// The rest is for tests.

pub fn nothing() void {}

pub fn add(a: u64, b: u64) u64 {
    return a + b;
}

export fn add_exported(a: u64, b: u64) u64 {
    return a + b;
}

pub fn checkedAdd(a: u64, b: u64) error{Overflow}!u64 {
    return std.math.add(u64, a, b);
}

pub fn check(n: u64) error{ Zero, Odd }!void {
    if (n == 0) return error.Zero;
    if (n % 2 == 1) return error.Odd;
}

pub fn countByte(text: []const u8, byte: u8) usize {
    return std.mem.countScalar(u8, text, byte);
}

export fn count_byte_exported(ptr: [*]const u8, len: usize, byte: u8) usize {
    return if (len == 0) 0 else countByte(ptr[0..len], byte);
}

/// Whether an empty string's pointer is one Zig allows.
pub fn isEmpty(text: []const u8, values: []u32) bool {
    return text.len == 0 and values.len == 0 and @intFromPtr(text.ptr) != 0 and @intFromPtr(values.ptr) != 0;
}

pub fn hash(text: []const u8) u64 {
    return std.hash.Wyhash.hash(0, text);
}

/// Fails with the error at index n in the list below.
pub fn fail(n: u8) !void {
    return switch (n) {
        0 => {},
        1 => error.FileNotFound,
        2 => error.PathAlreadyExists,
        3 => error.OperationUnsupported,
        4 => error.AccessDenied,
        5 => error.PermissionDenied,
        6 => error.OutOfMemory,
        7 => error.@"not a Go name",
        else => error.Unexpected,
    };
}

/// anyerror has no list of errors.
pub fn failWithAny(n: u8) anyerror!u16 {
    if (n > 0) return error.SomethingElse;
    return 7;
}

pub const Color = enum { red, green, blue };
pub const Level = enum(i16) { low = -5, high = 300 };
pub const Point = extern struct { x: f32, y: f32 };
pub const Rect = extern struct { min: Point, max: Point, id: u64, name: [8]u8 };
pub const Flags = packed struct(u16) { on: bool, count: u15 };

pub fn nextColor(color: Color) Color {
    return switch (color) {
        .red => .green,
        .green => .blue,
        .blue => .red,
    };
}

pub fn oppositeLevel(level: Level) error{AlreadyHigh}!Level {
    return if (level == .low) .high else error.AlreadyHigh;
}

pub fn half(n: f64) error{Negative}!f32 {
    return if (n < 0) error.Negative else @floatCast(n / 2);
}

pub fn not(value: bool) error{}!bool {
    return !value;
}

/// A Unicode character.
pub fn lower(char: u21) u21 {
    return if (char < 128) std.ascii.toLower(@intCast(char)) else char;
}

pub fn small(n: i5) error{Negative}!i5 {
    return if (n < 0) error.Negative else n;
}

pub fn makeRect(min: Point, max: Point, id: u64) error{Empty}!Rect {
    if (min.x >= max.x or min.y >= max.y) return error.Empty;
    return .{ .min = min, .max = max, .id = id, .name = "a rect\x00\x00".* };
}

pub fn center(rect: Rect) Point {
    return .{ .x = (rect.min.x + rect.max.x) / 2, .y = (rect.min.y + rect.max.y) / 2 };
}

pub fn toggle(flags: Flags) error{Off}!Flags {
    return if (flags.on) .{ .on = false, .count = flags.count + 1 } else error.Off;
}

pub fn double(values: []u32, floats: []const f64) f64 {
    for (values) |*v| v.* *= 2;
    var total: f64 = 0;
    for (floats) |f| total += f;
    return total;
}

pub fn increment(n: *u32) void {
    n.* += 1;
}

pub fn find(values: [*]const u32, len: usize, wanted: u32) ?*const u32 {
    for (values[0..len]) |*v| if (v.* == wanted) return v;
    return null;
}

pub fn readOptional(n: ?*const u64) error{Missing}!u64 {
    return (n orelse return error.Missing).*;
}

/// Needs more registers than there are.
pub fn join(a: []const u8, b: []const u8, c: []const u8, d: []const u8, out: []u8) error{NoSpaceLeft}!usize {
    return (try std.fmt.bufPrint(out, "{s}{s}{s}{s}", .{ a, b, c, d })).len;
}

pub fn crash(index: usize) error{Never}!u8 {
    const list = [_]u8{ 1, 2, 3 };
    return list[index];
}

/// Parameters called what generated code uses must still work.
pub fn names(zigoOut: u32, zig: u32, unsafe: u32, _: u32, max_depth: u32, nil: u32) error{Zero}!u32 {
    const total = zigoOut + zig + unsafe + max_depth + nil;
    return if (total == 0) error.Zero else total;
}

/// The same function as another one.
pub const plus = add;

// Go cannot call these, and zigo.go says why.

pub fn generic(value: anytype) void {
    _ = value;
}

pub inline fn inlined() void {}

// These are not functions for Go.

pub extern fn getpid() c_int;

fn private() void {}

pub const Type = struct {
    pub fn method(_: Type) void {}
};

pub const pointer: *const fn () void = &private;

pub var variable: u32 = 1;
