//! A library that zigo generates together with second.zig.

/// Divides a by b.
pub fn divide(a: i64, b: i64) error{DivisionByZero}!i64 {
    if (b == 0) return error.DivisionByZero;
    return @divTrunc(a, b);
}

/// Returns the item at i, and panics if there is none.
pub fn item(items: []const u32, i: usize) u32 {
    return items[i];
}
