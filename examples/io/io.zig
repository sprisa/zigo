//! Functions that take a std.Io. In Go, they take a context, which cancels
//! them, and their tasks run on goroutines.
const std = @import("std");
const Io = std.Io;

/// Counts the primes below limit, with a task for each part of the range.
pub fn countPrimes(io: Io, limit: u32) Io.Cancelable!u32 {
    const parts = 8;
    var counts: [parts]u32 = @splat(0);
    var group: Io.Group = .init;
    defer group.cancel(io);
    const step = limit / parts + 1;
    for (&counts, 0..) |*count, i| {
        const start: u32 = @intCast(i * step);
        group.async(io, countRange, .{ io, start, @min(start + step, limit), count });
    }
    try group.await(io);
    var total: u32 = 0;
    for (counts) |count| total += count;
    return total;
}

fn countRange(io: Io, start: u32, end: u32, count: *u32) Io.Cancelable!void {
    var n = @max(start, 2);
    while (n < end) : (n += 1) {
        if (n % 4096 == 0) try io.checkCancel();
        count.* += @intFromBool(isPrime(n));
    }
}

fn isPrime(n: u32) bool {
    var divisor: u32 = 2;
    while (divisor * divisor <= n) : (divisor += 1) {
        if (n % divisor == 0) return false;
    }
    return true;
}

/// Waits for a number of milliseconds. While it waits, it holds no thread.
pub fn sleep(io: Io, milliseconds: u32) Io.Cancelable!void {
    try io.sleep(.fromMilliseconds(milliseconds), .awake);
}
