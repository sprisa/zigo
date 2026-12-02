//! A library that zigo generates together with first.zig.
const std = @import("std");

/// Repeats text n times.
pub fn repeat(arena: std.mem.Allocator, text: []const u8, n: usize) ![]const u8 {
    const out = try arena.alloc(u8, try std.math.mul(usize, text.len, n));
    for (0..n) |i| @memcpy(out[i * text.len ..][0..text.len], text);
    return out;
}

/// Where a part of a text is.
pub const Span = struct { start: usize, len: usize };

/// Returns where needle first is in text, if it is.
pub fn find(text: []const u8, needle: []const u8) ?Span {
    const start = std.mem.find(u8, text, needle) orelse return null;
    return .{ .start = start, .len = needle.len };
}
