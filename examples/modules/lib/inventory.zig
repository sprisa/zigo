//! A library that imports a module from outside its directory. build.zig says
//! where the module is.
const prices = @import("prices");

/// Returns the price of quantity items, in cents.
export fn total(item: u32, quantity: u32) u64 {
    return prices.price(item) * @as(u64, quantity);
}
