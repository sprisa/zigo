//! Zig's own types in Go: structs, enums, slices and optional values. zigo
//! gives functions that take an allocator their memory.
const std = @import("std");

pub const Size = enum { small, medium, large };

pub const Item = struct {
    name: []const u8,
    size: Size,
    count: u32,
    /// The price of one, in cents, if it has one.
    price: ?u32,
};

pub const Summary = struct {
    /// The price of all of the items, in cents.
    total: u64,
    /// The names of the items that have no price.
    unpriced: []const []const u8,
};

/// Adds up the prices of items, and lists those that have none.
pub fn summarize(allocator: std.mem.Allocator, items: []const Item) !Summary {
    var total: u64 = 0;
    var unpriced: std.ArrayList([]const u8) = .empty;
    for (items) |item| {
        if (item.price) |price| {
            total += @as(u64, price) * item.count;
        } else {
            try unpriced.append(allocator, item.name);
        }
    }
    return .{ .total = total, .unpriced = try unpriced.toOwnedSlice(allocator) };
}

/// Returns the item of a size that there are most of, or null if there is
/// none of that size.
pub fn most(items: []const Item, size: Size) ?Item {
    var found: ?Item = null;
    for (items) |item| {
        if (item.size == size and (found == null or item.count > found.?.count)) found = item;
    }
    return found;
}
