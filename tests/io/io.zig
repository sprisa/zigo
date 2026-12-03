//! Functions that take a std.Io. In Go, they take a context, which cancels
//! them. While they wait, they do not hold a thread.
const std = @import("std");
const Io = std.Io;
const Cancelable = Io.Cancelable;

/// Waits for a number of nanoseconds.
pub fn sleep(io: Io, nanoseconds: u64) Cancelable!void {
    try io.sleep(.fromNanoseconds(nanoseconds), .awake);
}

/// The same, but it cannot fail. It returns whether it was canceled.
pub fn sleepInfallible(io: Io, nanoseconds: u64) bool {
    sleep(io, nanoseconds) catch return true;
    return false;
}

/// Looks for primes below limit, and checks whether it is canceled as it does.
pub fn countPrimes(limit: u32, io: Io) Cancelable!u32 {
    var count: u32 = 0;
    var n: u32 = 2;
    while (n < limit) : (n += 1) {
        try io.checkCancel();
        var divisor: u32 = 2;
        const prime = while (divisor * divisor <= n) : (divisor += 1) {
            if (n % divisor == 0) break false;
        } else true;
        count += @intFromBool(prime);
    }
    return count;
}

// A queue that Go code shares. Its calls wait for each other, whichever
// goroutines they are on.

var mutex: Io.Mutex = .init;
var not_empty: Io.Condition = .init;
var items: [1024]u64 = undefined;
var length: usize = 0;
var closed = false;

/// Adds an item to the queue.
pub fn push(io: Io, item: u64) error{ Canceled, Full, Closed }!void {
    try mutex.lock(io);
    defer mutex.unlock(io);
    if (closed) return error.Closed;
    if (length == items.len) return error.Full;
    items[length] = item;
    length += 1;
    not_empty.signal(io);
}

/// Waits for an item and takes it, or returns null if the queue is closed.
pub fn pop(io: Io) Cancelable!?u64 {
    try mutex.lock(io);
    defer mutex.unlock(io);
    while (length == 0) {
        if (closed) return null;
        try not_empty.wait(io, &mutex);
    }
    length -= 1;
    return items[length];
}

/// Closes the queue, or opens it again.
pub fn setClosed(io: Io, value: bool) void {
    mutex.lockUncancelable(io);
    defer mutex.unlock(io);
    closed = value;
    not_empty.broadcast(io);
}

var counter_mutex: Io.Mutex = .init;
var counter: u64 = 0;

/// Adds 1 to a counter n times, with a lock, and returns it. If n is 1, it
/// is only canceled if it did not add 1.
pub fn addMany(io: Io, n: u64, work: u64) Cancelable!u64 {
    for (0..n) |_| {
        try counter_mutex.lock(io);
        defer counter_mutex.unlock(io);
        const old = counter;
        for (0..work) |i| std.mem.doNotOptimizeAway(i);
        counter = old + 1;
    }
    counter_mutex.lockUncancelable(io);
    defer counter_mutex.unlock(io);
    return counter;
}

var event: Io.Event = .unset;

pub const Clock = enum { real, awake, boot, cpu_process };

fn clockOf(clock: Clock) Io.Clock {
    return switch (clock) {
        .real => .real,
        .awake => .awake,
        .boot => .boot,
        .cpu_process => .cpu_process,
    };
}

/// Waits until setEvent is called, or for a number of nanoseconds.
pub fn waitForEvent(io: Io, nanoseconds: u64, clock: Clock, deadline: bool) error{ Canceled, Timeout }!void {
    const timeout: Io.Timeout = .{ .duration = .{ .raw = .fromNanoseconds(nanoseconds), .clock = clockOf(clock) } };
    try event.waitTimeout(io, if (deadline) timeout.toDeadline(io) else timeout);
}

pub fn setEvent(io: Io) void {
    event.set(io);
}

pub fn resetEvent() void {
    event.reset();
}

/// Waits for a duration on a clock, or until a deadline, and returns how long
/// that clock says it took.
pub fn sleepOn(io: Io, nanoseconds: u64, clock: Clock, deadline: bool) Cancelable!u64 {
    const c = clockOf(clock);
    const start = c.now(io);
    const timeout: Io.Timeout = .{ .duration = .{ .raw = .fromNanoseconds(nanoseconds), .clock = c } };
    try (if (deadline) timeout.toDeadline(io) else timeout).sleep(io);
    return @intCast(start.durationTo(c.now(io)).nanoseconds);
}

/// Returns the time, in nanoseconds since 1970.
pub fn now(io: Io) i64 {
    return @intCast(Io.Clock.real.now(io).nanoseconds);
}

/// Waits until a time in the past.
pub fn sleepUntilPast(io: Io, clock: Clock) Cancelable!void {
    const c = clockOf(clock);
    const past: Io.Clock.Timestamp = .{ .raw = .{ .nanoseconds = c.now(io).nanoseconds - 1_000_000_000 }, .clock = c };
    try past.wait(io);
}

/// Each thread has its own time, and a call can change thread.
pub fn threadTimeIsUnavailable(io: Io) bool {
    const none = if (Io.Clock.cpu_thread.resolution(io)) |_| false else |err| err == error.ClockUnavailable;
    Io.sleep(io, .fromSeconds(1000), .cpu_thread) catch return false;
    return none and Io.Clock.cpu_thread.now(io).nanoseconds == 0;
}

// Cancelation. Each returns 0 if it does what std.Io says, and otherwise,
// which check failed. Each must be canceled while it waits.

fn untilCanceled(io: Io) bool {
    io.sleep(.fromSeconds(1000), .awake) catch return true;
    return false;
}

/// Only the first function that can be canceled is.
pub fn cancelOnce(io: Io) u32 {
    if (!untilCanceled(io)) return 1;
    io.checkCancel() catch return 2;
    io.sleep(.fromMilliseconds(2), .awake) catch return 3;
    io.recancel();
    // This one is canceled, without waiting.
    if (!untilCanceled(io)) return 4;
    io.checkCancel() catch return 5;
    io.recancel();
    if (io.checkCancel()) |_| return 6 else |_| {}
    return 0;
}

/// Nothing is canceled while it is protected, but it is afterwards.
pub fn cancelProtected(io: Io, nanoseconds: u64) u32 {
    const old = io.swapCancelProtection(.blocked);
    if (old != .unblocked) return 1;
    io.checkCancel() catch return 2;
    io.sleep(.fromNanoseconds(nanoseconds), .awake) catch return 3;
    var unused: u32 = 0;
    io.futexWaitTimeout(u32, &unused, 0, .{ .duration = .{ .raw = .fromMilliseconds(1), .clock = .awake } }) catch return 4;
    if (io.swapCancelProtection(old) != .blocked) return 5;
    // It can be canceled after that, rather than before.
    if (!untilCanceled(io)) return 6;
    return 0;
}

pub const CleanUpStep = enum(u32) { none, waiting, cleaning, done };

var clean_up_step: std.atomic.Value(CleanUpStep) = .init(.none);

/// Cleans up after it is canceled, and then says that it was.
pub fn cleanUp(io: Io, nanoseconds: u64) Cancelable!void {
    clean_up_step.store(.waiting, .release);
    sleep(io, 1000 * std.time.ns_per_s) catch |err| {
        const old = io.swapCancelProtection(.blocked);
        defer _ = io.swapCancelProtection(old);
        clean_up_step.store(.cleaning, .release);
        try sleep(io, nanoseconds);
        clean_up_step.store(.done, .release);
        return err;
    };
}

/// Returns how far cleanUp got, and sets it to next.
pub fn swapCleanUpStep(next: CleanUpStep) CleanUpStep {
    return clean_up_step.swap(next, .acq_rel);
}

pub fn cleanUpStepNow() CleanUpStep {
    return clean_up_step.load(.acquire);
}

const Counter = std.atomic.Value(u32);

fn sleepTask(io: Io, canceled: *Counter) Cancelable!void {
    io.sleep(.fromSeconds(1000), .awake) catch |err| {
        _ = canceled.fetchAdd(1, .monotonic);
        return err;
    };
}

/// A group ignores that its functions were canceled, but each of them must
/// be, and then the caller.
pub fn cancelGroup(io: Io) u32 {
    var canceled: Counter = .init(0);
    var group: Io.Group = .init;
    for (0..3) |_| group.async(io, sleepTask, .{ io, &canceled });
    group.await(io) catch return if (canceled.load(.monotonic) == 3) 0 else 1;
    if (canceled.load(.monotonic) != 3) return 2;
    if (io.checkCancel()) |_| return 3 else |_| {}
    // Canceled already, so this group's is not.
    group.async(io, checkTask, .{ io, &canceled });
    group.await(io) catch return 4;
    if (canceled.load(.monotonic) != 3) return 5;
    io.checkCancel() catch return 6;
    return 0;
}

fn checkTask(io: Io, canceled: *Counter) Cancelable!void {
    io.checkCancel() catch |err| {
        _ = canceled.fetchAdd(1, .monotonic);
        return err;
    };
}

/// What awaits a function gets its error, so only that says it was canceled.
pub fn cancelAsync(io: Io) u32 {
    var canceled: Counter = .init(0);
    var future = io.async(sleepTask, .{ io, &canceled });
    if (future.await(io)) |_| return 1 else |_| {}
    if (canceled.load(.monotonic) != 1) return 2;
    io.checkCancel() catch return 3;
    return 0;
}

fn protectTask(io: Io) void {
    _ = io.swapCancelProtection(.blocked);
}

/// Functions can be protected, but that ends when they do.
pub fn taskProtection(io: Io) u32 {
    var future = io.async(protectTask, .{io});
    future.await(io);
    if (io.swapCancelProtection(.unblocked) != .unblocked) return 1;
    var group: Io.Group = .init;
    group.async(io, protectTask, .{io});
    group.await(io) catch return 2;
    if (io.swapCancelProtection(.unblocked) != .unblocked) return 3;
    return 0;
}

fn square(n: u64) u64 {
    return n * n;
}

fn addSquare(n: u64, sum: *std.atomic.Value(u64)) void {
    _ = sum.fetchAdd(n * n, .monotonic);
}

/// Adds the squares of the numbers up to n, with functions that can run at
/// the same time. So what they share must be safe for that.
pub fn sumOfSquares(io: Io, n: u64) Cancelable!u64 {
    var first = io.async(square, .{n});
    defer _ = first.cancel(io);
    var sum: std.atomic.Value(u64) = .init(0);
    var group: Io.Group = .init;
    defer group.cancel(io);
    for (1..n) |i| group.async(io, addSquare, .{ i, &sum });
    try group.await(io);
    return sum.load(.monotonic) + first.await(io);
}

/// This needs a function to run at the same time. tests/tasks has more.
pub fn concurrent(io: Io) Io.ConcurrentError!u64 {
    var future = try io.concurrent(square, .{3});
    return future.await(io);
}

pub fn groupConcurrent(io: Io) Io.ConcurrentError!void {
    var sum: std.atomic.Value(u64) = .init(0);
    var group: Io.Group = .init;
    defer group.cancel(io);
    try group.concurrent(io, addSquare, .{ 3, &sum });
}

/// Calls recancel without being canceled.
pub fn recancelAnyway(io: Io) void {
    io.recancel();
}

/// Waits, and then adds up the bytes of text. Go's stack can move while it
/// waits, so text must not be on it.
pub fn sumLater(io: Io, text: []const u8) Cancelable!u64 {
    try io.sleep(.fromMicroseconds(100), .awake);
    var sum: u64 = 0;
    for (text) |c| sum += c;
    return sum;
}

// What zigo does not support.

/// Returns null if there is no such file.
pub fn openFile(io: Io, path: []const u8) !?void {
    const file = Io.Dir.cwd().openFile(io, path, .{}) catch |err| switch (err) {
        error.FileNotFound => return null,
        else => return err,
    };
    file.close(io);
}

/// This can fail with error.OperationUnsupported.
pub fn hardLink(io: Io) Io.Dir.HardLinkError!void {
    try Io.Dir.cwd().hardLink("a", Io.Dir.cwd(), "b", io, .{});
}

pub fn randomNumber(io: Io) u64 {
    var bytes: [8]u8 = undefined;
    io.random(&bytes);
    return @bitCast(bytes);
}

// An Io must not be used after the call that it was for.

var kept: ?Io = null;

pub fn keepIo(io: Io) void {
    kept = io;
}

pub fn useKeptIo() void {
    kept.?.sleep(.fromNanoseconds(1), .awake) catch {};
}

/// Uses another call's Io, if it is still going.
pub fn useKeptIoInstead(_: Io) void {
    useKeptIo();
}

/// Keeps its Io, and then waits.
pub fn keepIoAndSleep(io: Io, nanoseconds: u64) Cancelable!void {
    kept = io;
    try sleep(io, nanoseconds);
}

// These are all for how pausing works.

/// Panics after it waits.
pub fn panicAfterSleep(io: Io, nanoseconds: u64) void {
    io.sleep(.fromNanoseconds(nanoseconds), .awake) catch {};
    @panic("after a sleep");
}

/// Uses many registers and some of its stack, waits n times, and checks that
/// they did not change.
pub fn keepRegisters(io: Io, n: u32, seed: u64) bool {
    var ints: [12]u64 = undefined;
    var floats: [16]f64 = undefined;
    for (&ints, 0..) |*v, i| v.* = seed +% i;
    for (&floats, 0..) |*v, i| v.* = @floatFromInt((seed +% i) % 1000);
    var memory: [4096]u8 = undefined;
    @memset(&memory, @truncate(seed));
    var a, var b, var c, var d, var e, var f, var g, var h, var i, var j, var k, var l = ints;
    var fa, var fb, var fc, var fd, var fe, var ff, var fg, var fh, var fi, var fj, _, _, _, _, _, _ = floats;
    for (0..n) |_| {
        io.sleep(.zero, .awake) catch return false;
        a +%= 1;
        b +%= 2;
        c +%= 3;
        d +%= 4;
        e +%= 5;
        f +%= 6;
        g +%= 7;
        h +%= 8;
        i +%= 9;
        j +%= 10;
        k +%= 11;
        l +%= 12;
        fa += 1;
        fb += 2;
        fc += 3;
        fd += 4;
        fe += 5;
        ff += 6;
        fg += 7;
        fh += 8;
        fi += 9;
        fj += 10;
    }
    for ([_]u64{ a, b, c, d, e, f, g, h, i, j, k, l }, ints, 1..) |now_is, was, step| {
        if (now_is != was +% step * n) return false;
    }
    for ([_]f64{ fa, fb, fc, fd, fe, ff, fg, fh, fi, fj }, floats[0..10], 1..) |now_is, was, step| {
        if (now_is != was + @as(f64, @floatFromInt(step * n))) return false;
    }
    for (memory) |byte| if (byte != @as(u8, @truncate(seed))) return false;
    return true;
}

pub const Person = struct { name: []const u8, age: ?u8 };

/// Waits while it has Go's values, zigo's memory, and a struct to change.
/// Go's io and context parameters do not depend on their order, or names.
pub fn rename(ctx: []const u8, gpa: std.mem.Allocator, person: *Person, context: u64, io: Io) ![]const []const u8 {
    const old = try gpa.dupe(u8, person.name);
    try io.sleep(.fromNanoseconds(context), .awake);
    person.name = try std.mem.concat(gpa, u8, &.{ ctx, " ", old });
    const names = try gpa.alloc([]const u8, 2);
    names[0] = old;
    names[1] = person.name;
    if (person.age == null) return error.NoAge;
    return names;
}

/// Has more parameters than there are registers for them.
pub fn many(a: u64, b: u64, c: u64, d: u64, io: Io, e: u64, f: u64, g: f64) Cancelable!f64 {
    try io.sleep(.fromMilliseconds(1), .awake);
    return @as(f64, @floatFromInt(a + b + c + d + e + f)) + g;
}

/// Can fail in any way.
pub fn anyError(io: Io, cancel: bool) anyerror!void {
    _ = io;
    return if (cancel) error.Canceled else error.Other;
}

// For benchmarks.

pub fn nothing() void {}

pub fn nothingWithIo(_: Io) void {}

pub fn checkCancel(io: Io, n: u64) Cancelable!void {
    for (0..n) |_| try io.checkCancel();
}

pub fn wake(io: Io, n: u64) void {
    var unused: u32 = 0;
    for (0..n) |_| io.futexWake(u32, &unused, 1);
}
