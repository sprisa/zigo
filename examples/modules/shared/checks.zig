//! A module that the library only imports indirectly.

pub noinline fn inRange(item: u32, count: u32) void {
    if (item >= count) @panic("no such item");
}
