//! Zig's tasks. Each has its own goroutine, so they can run at the same time,
//! and do not hold a thread while they wait.
const std = @import("std");
const Io = std.Io;
const Group = Io.Group;
const Cancelable = Io.Cancelable;

fn work(n: u64) u64 {
    var x: u64 = n;
    for (0..n) |i| {
        x = x *% 6364136223846793005 +% i;
        std.mem.doNotOptimizeAway(x);
    }
    return x;
}

/// CPU work in n tasks, and whether the results are right.
pub fn parallel(io: Io, tasks: u32, n: u64) Io.ConcurrentError!bool {
    var futures: [64]Io.Future(u64) = undefined;
    for (futures[0..tasks]) |*f| f.* = try io.concurrent(work, .{n});
    var ok = true;
    const want = work(1000);
    for (futures[0..tasks]) |*f| {
        const got = f.await(io);
        if (n == 1000 and got != want) ok = false;
    }
    return ok;
}

pub fn sequential(tasks: u32, n: u64) void {
    for (0..tasks) |_| _ = work(n);
}

fn nothing() void {}

/// Starts and awaits a task, n times.
pub fn spawnMany(io: Io, n: u64) Io.ConcurrentError!void {
    for (0..n) |_| {
        var f = try io.concurrent(nothing, .{});
        f.await(io);
    }
}

pub fn groupMany(io: Io, n: u64) Io.Cancelable!void {
    var g: Io.Group = .init;
    for (0..n) |_| g.async(io, nothing, .{});
    try g.await(io);
}

fn fib(io: Io, n: u32) Io.ConcurrentError!u64 {
    if (n < 2) return n;
    var a = try io.concurrent(fib, .{ io, n - 1 });
    const b = fib(io, n - 2);
    const x = a.await(io);
    return (try x) + (try b);
}

/// Tasks that start tasks.
pub fn fibonacci(io: Io, n: u32) Io.ConcurrentError!u64 {
    return fib(io, n);
}

fn sleeper(io: Io, canceled: *std.atomic.Value(u32)) Io.Cancelable!void {
    io.sleep(.fromSeconds(1000), .awake) catch |err| {
        _ = canceled.fetchAdd(1, .monotonic);
        return err;
    };
}

/// ctx ends while it awaits a group. Returns 0, or which check failed.
pub fn cancelGroup(io: Io, n: u32) u32 {
    var canceled: std.atomic.Value(u32) = .init(0);
    var g: Io.Group = .init;
    for (0..n) |_| g.concurrent(io, sleeper, .{ io, &canceled }) catch return 1;
    if (g.await(io)) |_| return 2 else |_| {}
    if (canceled.load(.monotonic) != n) return 3;
    io.checkCancel() catch return 4;
    return 0;
}

/// The same for a future, whose error says it was canceled.
pub fn cancelFuture(io: Io) u32 {
    var canceled: std.atomic.Value(u32) = .init(0);
    var f = io.concurrent(sleeper, .{ io, &canceled }) catch return 1;
    if (f.await(io)) |_| return 2 else |_| {}
    if (canceled.load(.monotonic) != 1) return 3;
    io.checkCancel() catch return 4;
    return 0;
}

var started: Io.Event = .unset;
var release: Io.Event = .unset;

fn ignores(io: Io) void {
    started.set(io);
    release.waitUncancelable(io);
}

pub fn waitStarted(io: Io) void {
    started.waitUncancelable(io);
}

pub fn releaseTask(io: Io) void {
    release.set(io);
}

pub fn resetEvents() void {
    started.reset();
    release.reset();
}

/// If what it awaits does not use the cancelation, it is this task's.
pub fn cancelUnused(io: Io) u32 {
    var f = io.concurrent(ignores, .{io}) catch return 1;
    f.await(io);
    if (io.checkCancel()) |_| return 2 else |_| {}
    return 0;
}

var mutex: Io.Mutex = .init;

fn panics(io: Io) void {
    io.sleep(.fromMilliseconds(1), .awake) catch {};
    @panic("in a task");
}

fn waits(io: Io) void {
    while (true) io.sleep(.fromSeconds(1000), .awake) catch {};
}

/// One of its tasks panics, while the others, and it, wait.
pub fn taskPanics(io: Io, n: u32) Io.ConcurrentError!void {
    var g: Io.Group = .init;
    for (0..n) |_| try g.concurrent(io, waits, .{io});
    var f = try io.concurrent(panics, .{io});
    g.await(io) catch {};
    f.await(io);
}

/// It panics, while its tasks wait.
pub fn rootPanics(io: Io, n: u32) Io.ConcurrentError!void {
    var g: Io.Group = .init;
    for (0..n) |_| try g.concurrent(io, waits, .{io});
    @panic("in the call");
}

var count: u64 = 0;

fn adds(io: Io, n: u32) Io.Cancelable!void {
    for (0..n) |_| {
        try mutex.lock(io);
        defer mutex.unlock(io);
        count += 1;
    }
}

/// Tasks that share a lock.
pub fn shareLock(io: Io, tasks: u32, n: u32) !u64 {
    count = 0;
    var g: Io.Group = .init;
    defer g.cancel(io);
    for (0..tasks) |_| try g.concurrent(io, adds, .{ io, n });
    try g.await(io);
    return count;
}

const Big = struct { values: [300]u64, v: @Vector(4, u32) };

fn bigTask(b: Big, io: Io) Big {
    io.sleep(.fromNanoseconds(1000), .awake) catch {};
    var r = b;
    for (&r.values) |*v| v.* +%= 1;
    r.v += @splat(1);
    return r;
}

/// Large arguments and results, with their alignment.
pub fn big(io: Io, n: u64) !bool {
    var b: Big = .{ .values = @splat(n), .v = @splat(7) };
    var f = try io.concurrent(bigTask, .{ b, io });
    b.values = @splat(0);
    const r = f.await(io);
    for (r.values) |v| if (v != n + 1) return false;
    return r.v[3] == 8;
}

// Cleaning up, which must not be canceled.

var go_on: Io.Event = .unset;
var began: Io.Event = .unset;

pub fn waitBegan(io: Io) void {
    began.waitUncancelable(io);
}
pub fn goOn(io: Io) void {
    go_on.set(io);
}
pub fn resetCleanup() void {
    go_on.reset();
    began.reset();
}

const Counts = struct { done: std.atomic.Value(u32) = .init(0), canceled: std.atomic.Value(u32) = .init(0) };

/// Anything in it that is canceled is a bug.
fn cleanUpTask(io: Io, c: *Counts, hold: bool) Cancelable!void {
    cleanUpSteps(io, hold) catch |err| {
        _ = c.canceled.fetchAdd(1, .monotonic);
        return err;
    };
    _ = c.done.fetchAdd(1, .monotonic);
}

fn cleanUpSteps(io: Io, hold: bool) Cancelable!void {
    try io.checkCancel();
    if (hold) {
        began.set(io);
        try go_on.wait(io);
    }
    try io.checkCancel();
    try io.sleep(.fromMicroseconds(200), .awake);
    var l: Io.Mutex = .init;
    try l.lock(io);
    l.unlock(io);
}

fn cleanUp(io: Io, n: u32, hold: bool) error{Bug}!void {
    const old = io.swapCancelProtection(.blocked);
    defer _ = io.swapCancelProtection(old);
    var c: Counts = .{};
    var g: Group = .init;
    for (0..n) |_| g.async(io, cleanUpTask, .{ io, &c, hold });
    g.await(io) catch return error.Bug;
    if (c.done.load(.monotonic) != n or c.canceled.load(.monotonic) != 0) return error.Bug;
}

/// It is canceled first, and then cleans up.
pub fn cleanAfterCancel(io: Io, n: u32) error{ Canceled, Bug }!void {
    io.sleep(.fromSeconds(1000), .awake) catch |err| {
        try cleanUp(io, n, false);
        io.checkCancel() catch return error.Bug; // Only once.
        return err;
    };
    return error.Bug;
}

/// It fails, and its context ends while it cleans up. If check, it then sees
/// that it was canceled.
pub fn cleanAfterError(io: Io, n: u32, check_after: bool) error{ Canceled, Bug, Broken }!void {
    try cleanUp(io, n, true);
    if (check_after) {
        try io.checkCancel();
        return error.Bug;
    }
    return error.Broken;
}

fn workerThatCleansUp(io: Io, n: u32, bug: *std.atomic.Value(u32)) Cancelable!void {
    cleanUp(io, n, true) catch bug.store(1, .monotonic);
    // It can be canceled after that, rather than before.
    sleepForever(io) catch |err| return err;
    bug.store(2, .monotonic);
}

/// A task cleans up, and is canceled during that. Returns 0, or which check failed.
pub fn cleanInTask(io: Io, n: u32) Io.ConcurrentError!u32 {
    var bug: std.atomic.Value(u32) = .init(0);
    var g: Group = .init;
    try g.concurrent(io, workerThatCleansUp, .{ io, n, &bug });
    g.await(io) catch {};
    return bug.load(.monotonic);
}

const Shared = struct {
    mutex: Io.Mutex = .init,
    condition: Io.Condition = .init,
    waiting: std.atomic.Value(u32) = .init(0),
    working: std.atomic.Value(u32) = .init(0),
    stopped: std.atomic.Value(u32) = .init(0),
};

fn conditionWaiter(io: Io, s: *Shared) Cancelable!void {
    defer _ = s.stopped.fetchAdd(1, .monotonic);
    try s.mutex.lock(io);
    defer s.mutex.unlock(io);
    _ = s.waiting.fetchAdd(1, .monotonic);
    while (true) try s.condition.wait(io, &s.mutex);
}

fn busy(io: Io, s: *Shared) Cancelable!void {
    defer _ = s.stopped.fetchAdd(1, .monotonic);
    _ = s.working.fetchAdd(1, .monotonic);
    while (true) {
        try io.checkCancel();
        _ = work(50);
    }
}

/// Workers that wait or work. The caller awaits them, or is one, and cancels
/// them when it is canceled. Returns how many did not stop.
pub fn reachAll(io: Io, n: u32, caller_works: bool) Io.ConcurrentError!u32 {
    var s: Shared = .{};
    var g: Group = .init;
    for (0..n) |i| if (i % 2 == 0) try g.concurrent(io, conditionWaiter, .{ io, &s }) else try g.concurrent(io, busy, .{ io, &s });
    while (s.waiting.load(.monotonic) + s.working.load(.monotonic) < n) io.sleep(.fromMicroseconds(100), .awake) catch io.recancel();
    if (caller_works) {
        while (true) {
            io.checkCancel() catch break;
            _ = work(50);
        }
        g.cancel(io);
    } else if (g.await(io)) |_| return 1000 else |_| {}
    return n - s.stopped.load(.monotonic);
}

fn peakTask(io: Io, active: *std.atomic.Value(u32), peak: *std.atomic.Value(u32), expected: u32) void {
    const now = active.fetchAdd(1, .acq_rel) + 1;
    _ = peak.fetchMax(now, .acq_rel);
    // Others can take a while to start.
    for (0..10_000) |_| {
        if (peak.load(.acquire) >= expected) break;
        io.sleep(.fromMilliseconds(1), .awake) catch {};
    }
    // For any more than that.
    io.sleep(.fromMilliseconds(10), .awake) catch {};
    _ = active.fetchSub(1, .acq_rel);
}

/// The most of n async functions that ran at the same time. They wait for
/// expected of them to.
pub fn peakWorkers(io: Io, n: u32, expected: u32) u32 {
    var active: std.atomic.Value(u32) = .init(0);
    var peak: std.atomic.Value(u32) = .init(0);
    var g: Group = .init;
    for (0..n) |_| g.async(io, peakTask, .{ io, &active, &peak, expected });
    g.await(io) catch {};
    return peak.load(.monotonic);
}

pub fn concurrentOnce(io: Io) Io.ConcurrentError!void {
    var f = try io.concurrent(nothing, .{});
    f.await(io);
}

/// Cleans up whether or not tasks can start.
pub fn cleanUpOnly(io: Io, n: u32) error{Bug}!void {
    return cleanUp(io, n, false);
}

fn checks(io: Io, n: u64) Cancelable!void {
    for (0..n) |_| try io.checkCancel();
}

/// Each task calls checkCancel n times.
pub fn checkInTasks(io: Io, tasks: u32, n: u64) !void {
    var g: Group = .init;
    defer g.cancel(io);
    for (0..tasks) |_| try g.concurrent(io, checks, .{ io, n });
    try g.await(io);
}

fn blockThread(ms: u32) void {
    const t: std.posix.timespec = .{ .sec = ms / 1000, .nsec = @as(isize, ms % 1000) * 1_000_000 };
    _ = std.posix.system.nanosleep(&t, null);
}

/// Tasks in system calls that cannot be canceled, which other tasks must not
/// wait for. Returns how long the others took, in microseconds.
pub fn blockTasks(io: Io, n: u32, ms: u32) Io.ConcurrentError!u64 {
    var g: Group = .init;
    defer g.cancel(io);
    for (0..n) |_| try g.concurrent(io, blockThread, .{ms});
    const start = Io.Clock.awake.now(io);
    for (0..100) |_| {
        var f = try io.concurrent(nothing, .{});
        f.await(io);
    }
    return @intCast(@divTrunc(start.durationTo(Io.Clock.awake.now(io)).nanoseconds, 1000));
}

fn deep(n: usize) u64 {
    var buffer: [4096]u8 = undefined;
    @memset(&buffer, @truncate(n));
    std.mem.doNotOptimizeAway(&buffer);
    return if (n <= buffer.len) buffer[0] else deep(n - buffer.len) + buffer[1];
}

/// Uses about this many bytes of a task's stack.
pub fn deepTask(io: Io, bytes: usize) Io.ConcurrentError!u64 {
    var f = try io.concurrent(deep, .{bytes});
    return f.await(io);
}

fn allocTask(gpa: std.mem.Allocator, seed: u64, n: u32, bad: *std.atomic.Value(u32)) void {
    allocate(gpa, seed, n) catch |err| bad.store(if (err == error.Corrupt) 1 else 2, .monotonic);
}

fn allocate(gpa: std.mem.Allocator, seed: u64, n: u32) !void {
    var prng: std.Random.DefaultPrng = .init(seed);
    const random = prng.random();
    var held: [16][]u8 = @splat(&.{});
    var marks: [16]u8 = @splat(0);
    for (0..n) |_| {
        const i = random.uintLessThan(usize, held.len);
        for (held[i]) |b| if (b != marks[i]) return error.Corrupt;
        switch (random.uintLessThan(u8, 3)) {
            0 => {
                gpa.free(held[i]);
                held[i] = try gpa.alloc(u8, random.uintLessThan(usize, 300));
            },
            1 => held[i] = try gpa.realloc(held[i], random.uintLessThan(usize, 600)),
            else => if (gpa.resize(held[i], held[i].len / 2)) {
                held[i].len /= 2;
            },
        }
        marks[i] = random.int(u8);
        @memset(held[i], marks[i]);
    }
}

/// 0, 1 if memory was in use twice, or 2 if there was none.
pub fn allocInTasks(io: Io, gpa: std.mem.Allocator, tasks: u32, n: u32) Io.ConcurrentError!u32 {
    var bad: std.atomic.Value(u32) = .init(0);
    var g: Group = .init;
    for (0..tasks) |i| try g.concurrent(io, allocTask, .{ gpa, i, n, &bad });
    g.await(io) catch {};
    return bad.load(.monotonic);
}

fn smallAllocs(gpa: std.mem.Allocator, n: u64) void {
    for (0..n) |_| {
        const p = gpa.create(u64) catch return;
        std.mem.doNotOptimizeAway(p);
        gpa.destroy(p);
    }
}

pub fn allocShared(io: Io, gpa: std.mem.Allocator, tasks: u32, n: u64) Io.ConcurrentError!void {
    var g: Group = .init;
    for (0..tasks) |_| try g.concurrent(io, smallAllocs, .{ gpa, n });
    g.await(io) catch {};
}

pub fn allocAlone(gpa: std.mem.Allocator, n: u64) void {
    smallAllocs(gpa, n);
}

fn textTask(gpa: std.mem.Allocator, i: usize, out: *[]const u8) void {
    out.* = std.fmt.allocPrint(gpa, "task {d} {s}", .{ i, &@as([50]u8, @splat('x')) }) catch "none";
}

/// Returns text that tasks, which have ended, allocated.
pub fn textFromTasks(io: Io, gpa: std.mem.Allocator, n: u32) ![]const []const u8 {
    const texts = try gpa.alloc([]const u8, n);
    var g: Group = .init;
    for (texts, 0..) |*t, i| try g.concurrent(io, textTask, .{ gpa, i, t });
    try g.await(io);
    return texts;
}

fn allocThenWait(io: Io, gpa: std.mem.Allocator) void {
    _ = gpa.alloc(u8, 100_000) catch return;
    while (true) io.sleep(.fromSeconds(1000), .awake) catch {};
}

/// Panics, with memory that tasks allocated.
pub fn panicWithMemory(io: Io, gpa: std.mem.Allocator, n: u32) Io.ConcurrentError!void {
    var g: Group = .init;
    for (0..n) |_| try g.concurrent(io, allocThenWait, .{ io, gpa });
    io.sleep(.fromMilliseconds(1), .awake) catch {};
    @panic("with memory");
}

// Tasks that are left, or panic.

fn sleepForever(io: Io) Cancelable!void {
    try io.sleep(.fromSeconds(1000), .awake);
}

/// Returns before its tasks end.
pub fn forgetGroup(io: Io, n: u32) Io.ConcurrentError!void {
    var g: Group = .init;
    for (0..n) |_| try g.concurrent(io, sleepForever, .{io});
}

/// The same, with a future whose task has ended, if finished.
pub fn forgetFuture(io: Io, finished: bool) Io.ConcurrentError!void {
    if (finished) {
        var done: std.atomic.Value(u32) = .init(0);
        _ = try io.concurrent(setDone, .{&done});
        while (done.load(.acquire) == 0) std.atomic.spinLoopHint();
    } else _ = try io.concurrent(sleepForever, .{io});
}

fn setDone(done: *std.atomic.Value(u32)) void {
    done.store(1, .release);
}

fn startsAnother(io: Io) void {
    sleepForever(io) catch {};
    // It was canceled, because it was forgotten.
    _ = io.concurrent(sleepForever, .{io}) catch {};
}

/// Forgets a task that starts another when it is canceled.
pub fn forgetOneThatStartsAnother(io: Io) Io.ConcurrentError!void {
    _ = try io.concurrent(startsAnother, .{io});
}

fn givesBack(io: Io) void {
    started.set(io);
    sleepForever(io) catch io.recancel();
}

/// Awaits a task that is canceled, and gives that back. So this must be
/// canceled, even if Go has not told it yet that its context ended.
pub fn cancelGivenBack(io: Io) Io.ConcurrentError!u32 {
    io.checkCancel() catch return 1; // So that Go will.
    var f = try io.concurrent(givesBack, .{io});
    f.await(io);
    if (io.checkCancel()) |_| return 2 else |_| {}
    return 0;
}

var busy_ended: std.atomic.Value(u32) = .init(0);

fn staysBusy(io: Io, running: *std.atomic.Value(u32)) void {
    running.store(1, .release);
    spinFor(io, 30); // It does not stop when it is canceled.
    busy_ended.store(1, .release);
}

/// Forgets a task that does not stop at once, or panics while it runs.
pub fn leaveBusy(io: Io, panic: bool) Io.ConcurrentError!void {
    busy_ended.store(0, .release);
    const running = struct {
        var value: std.atomic.Value(u32) = .init(0);
    };
    running.value.store(0, .release);
    _ = try io.concurrent(staysBusy, .{ io, &running.value });
    while (running.value.load(.acquire) == 0) std.atomic.spinLoopHint();
    if (panic) @panic("while it is busy");
}

/// Whether that task has ended.
pub fn busyEnded() bool {
    return busy_ended.load(.acquire) == 1;
}

var reused_waited = false;

fn finishLater(io: Io, done: *std.atomic.Value(u32)) void {
    io.sleep(.fromMilliseconds(5), .awake) catch {};
    done.store(1, .release);
}

/// Forgets a group, and then uses its memory for another, which it awaits.
pub fn reuseForgottenGroup(io: Io) Io.ConcurrentError!void {
    reused_waited = false;
    var done: std.atomic.Value(u32) = .init(0);
    var g: Group = .init;
    try g.concurrent(io, sleepForever, .{io});
    g = .init;
    try g.concurrent(io, finishLater, .{ io, &done });
    g.await(io) catch {};
    reused_waited = done.load(.acquire) == 1;
}

/// Whether that waited for the other group, and not for the one it forgot.
pub fn reusedGroupWaited() bool {
    return reused_waited;
}

fn addOne(n: *std.atomic.Value(u32)) void {
    _ = n.fetchAdd(1, .monotonic);
}

fn addsToGroup(io: Io, g: *Group, ready: *std.atomic.Value(u32), n: *std.atomic.Value(u32), all: u32) void {
    _ = ready.fetchAdd(1, .acq_rel);
    while (ready.load(.acquire) < all) std.atomic.spinLoopHint();
    g.concurrent(io, addOne, .{n}) catch {};
}

/// Tasks that all start others in the same empty group at once. It returns
/// how many ran before it stopped waiting for them.
pub fn shareEmptyGroup(io: Io, tasks: u32) !u32 {
    var ready: std.atomic.Value(u32) = .init(0);
    var n: std.atomic.Value(u32) = .init(0);
    var shared: Group = .init;
    var g: Group = .init;
    for (0..tasks) |_| try g.concurrent(io, addsToGroup, .{ io, &shared, &ready, &n, tasks });
    try g.await(io);
    try shared.await(io);
    return n.load(.monotonic);
}

var kept_future: ?Io.Future(void) = null;
var kept_group: Group = .init;

/// Keeps a future and a group, which only its own call can use.
pub fn keep(io: Io) Io.ConcurrentError!void {
    kept_future = try io.concurrent(nothing, .{});
    kept_group = .init;
    try kept_group.concurrent(io, nothing, .{});
}

/// If has_tasks, this call has its own, which it must not await instead.
pub fn awaitKeptFuture(io: Io, has_tasks: bool) Io.ConcurrentError!void {
    if (has_tasks) _ = try io.concurrent(nothing, .{});
    kept_future.?.await(io);
}

pub fn awaitKeptGroup(io: Io, has_tasks: bool) Io.ConcurrentError!void {
    var g: Group = .init;
    if (has_tasks) try g.concurrent(io, nothing, .{});
    kept_group.await(io) catch {};
}

fn addsWhenCanceled(io: Io, g: *Group, canceled: *std.atomic.Value(u32)) Cancelable!void {
    sleepForever(io) catch |err| {
        g.concurrent(io, sleeper, .{ io, canceled }) catch {};
        return err;
    };
}

/// Cancels a group whose tasks then add others to it. Returns how many of
/// those were canceled.
pub fn addToCanceledGroup(io: Io, n: u32) Io.ConcurrentError!u32 {
    var canceled: std.atomic.Value(u32) = .init(0);
    var g: Group = .init;
    for (0..n) |_| try g.concurrent(io, addsWhenCanceled, .{ io, &g, &canceled });
    g.cancel(io);
    return canceled.load(.monotonic);
}

pub fn addToKeptGroup(io: Io) Io.ConcurrentError!void {
    try kept_group.concurrent(io, nothing, .{});
}

fn spinFor(io: Io, milliseconds: i64) void {
    const start = Io.Clock.awake.now(io);
    while (start.durationTo(Io.Clock.awake.now(io)).nanoseconds < milliseconds * std.time.ns_per_ms) {}
}

fn panicsLater(io: Io, running: *std.atomic.Value(u32)) void {
    _ = running.fetchAdd(1, .acq_rel);
    spinFor(io, 5); // It does not pause.
    @panic("in a task, too");
}

/// It panics at about the same time as its tasks, in any order.
pub fn allPanic(io: Io, n: u32) Io.ConcurrentError!void {
    var running: std.atomic.Value(u32) = .init(0);
    var g: Group = .init;
    for (0..n) |_| try g.concurrent(io, panicsLater, .{ io, &running });
    while (running.load(.acquire) < n) std.atomic.spinLoopHint();
    @panic("in the call, too");
}

var shared_lock: Io.Mutex = .init;
var lock_held: std.atomic.Value(u32) = .init(0);
var panic_now: std.atomic.Value(u32) = .init(0);

fn unlocksAfterPanic(io: Io) void {
    shared_lock.lockUncancelable(io);
    lock_held.store(1, .release);
    while (panic_now.load(.acquire) == 0) std.atomic.spinLoopHint();
    spinFor(io, 30);
    shared_lock.unlock(io);
}

fn panicsWhenTold() void {
    while (panic_now.load(.acquire) == 0) std.atomic.spinLoopHint();
    @panic("when told");
}

/// One task panics, and then another unlocks what another call waits for.
pub fn panicThenUnlock(io: Io) Io.ConcurrentError!void {
    var g: Group = .init;
    try g.concurrent(io, unlocksAfterPanic, .{io});
    try g.concurrent(io, panicsWhenTold, .{});
    g.await(io) catch {};
}

pub fn lockIsHeld() bool {
    return lock_held.load(.acquire) == 1;
}

pub fn panicNow() void {
    panic_now.store(1, .release);
}

/// Waits for the lock.
pub fn lockAndUnlock(io: Io) void {
    shared_lock.lockUncancelable(io);
    shared_lock.unlock(io);
    lock_held.store(0, .release);
    panic_now.store(0, .release);
}
