//! A module that imports another.
const checks = @import("checks");

const list = [_]u64{ 250, 1200, 75 };

pub fn price(item: u32) u64 {
    checks.inRange(item, list.len);
    return list[item];
}
