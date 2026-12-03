//! zigo's first example. Each pub fn is a Go function, with Go's types.
const std = @import("std");

/// Adds up the numbers in text, which are separated by commas.
pub fn sum(text: []const u8) !i64 {
    var total: i64 = 0;
    var parts = std.mem.splitScalar(u8, text, ',');
    while (parts.next()) |part| total += try std.fmt.parseInt(i64, part, 10);
    return total;
}

/// Returns a greeting for name. zigo gives the function its allocator, and
/// copies the result into Go's memory.
pub fn greet(allocator: std.mem.Allocator, name: []const u8) ![]const u8 {
    return std.fmt.allocPrint(allocator, "Hello, {s}!", .{name});
}
