//! The std.Io that zigo gives to functions that take one.
//!
//! To wait, Zig code pauses: it saves its registers on its stack, and returns
//! to Go with a request, as if the call had ended. Go waits as it does for
//! anything else, without holding a thread, and then continues the Zig code,
//! maybe on another thread. io_native.go has the other half of this.
//!
//! Each of a call's tasks, such as those that Io.concurrent starts, runs like
//! this on its own goroutine and stack. tasks_native.go starts them.
const std = @import("std");
const builtin = @import("builtin");
const zigo = @import("../zigo.zig");
const layout = @import("../layout.zig");
const Memory = @import("values.zig").Memory;
const Io = std.Io;

/// A task: either a call that has an Io, which is the root of its tasks, or
/// one of them. It is in its stack's panic record, and io_native.go has the
/// same struct.
const Task = extern struct {
    /// Zig's stack pointer while it is paused.
    sp: usize,
    /// Go can change none to requested at any time.
    cancel: std.atomic.Value(Cancel),
    /// Whether it has not ended.
    active: u32,
    /// Only Zig uses this.
    protection: u32,
    /// Whether Go changes cancel when the task is canceled.
    watching: u32,
    /// The address of the root, which is also the userdata of the Io that
    /// all of its tasks share.
    root: usize,
    /// For the allocator that they share. Only the root's lock is used.
    memory_lock: std.atomic.Value(u32),
    chunk: Chunk,

    /// What is left of the last memory that a task added, and its size. The
    /// root uses the start of its call's Memory first, which chunk is not for.
    const Chunk = extern struct { memory: Memory, size: usize };

    const Cancel = enum(u32) {
        none = 0,
        /// The next function that can be canceled returns error.Canceled.
        requested = 1,
        /// One did, so others do not, unless recancel is called.
        acknowledged = 2,
    };

    /// Returns the task for an Io's userdata. Pausing only works on the
    /// stack of a call that has not ended.
    fn get(userdata: ?*anyopaque) *Task {
        const task = here();
        if (task.active == 0 or @intFromPtr(userdata) != task.root)
            @panic("a std.Io was used outside the call that it was for");
        return task;
    }

    /// Returns where this stack's task is.
    fn here() *Task {
        const slot = @frameAddress() & ~@as(usize, layout.slot_size - 1);
        return @ptrFromInt(slot + layout.panic_info_at + layout.io_task_at);
    }

    fn info(task: *Task) *zigo.PanicInfo {
        return @ptrFromInt(@intFromPtr(task) - layout.io_task_at);
    }

    fn cancelable(task: *Task) bool {
        return task.protection == 0 and task.cancel.load(.monotonic) != .acknowledged;
    }

    fn acknowledge(task: *Task) error{Canceled} {
        task.cancel.store(.acknowledged, .monotonic);
        return error.Canceled;
    }

    /// Whether it must return error.Canceled, as far as it knows. For the
    /// root, Go only says so after a request to watch.
    fn isCanceled(task: *Task) bool {
        return task.protection == 0 and task.cancel.load(.monotonic) == .requested;
    }

    fn check(task: *Task) Io.Cancelable!void {
        if (task.isCanceled()) return task.acknowledge();
    }

    /// Pauses until Go has done what the request says.
    fn send(task: *Task, request: Request) Io.Cancelable!Reply {
        try task.check();
        var r = request;
        r.cancelable = @intFromBool(task.cancelable());
        const reply: Reply = @fromBackingInt(@intCast(pause(&r, task.info())));
        return if (reply == .canceled) task.acknowledge() else reply;
    }

    fn sendUncancelable(task: *Task, request: Request) Reply {
        var r = request;
        return @fromBackingInt(@intCast(pause(&r, task.info())));
    }
};

comptime {
    std.debug.assert(layout.io_task_at >= layout.call_all_signals + 8);
    std.debug.assert(layout.io_task_at + @sizeOf(Task) <= layout.panic_info_size);
}

/// What Go is to do. io_native.go has the same struct.
const Request = extern struct {
    op: enum(u32) {
        /// Set cancel when the call is canceled.
        watch = 0,
        sleep = 1,
        /// Wait until something wakes address, if it still has value.
        wait = 2,
        /// Wake up to value of those waiting for address.
        wake = 3,
        /// Start a task. If value is 0, it does not need its own.
        spawn = 4,
        /// Wait for the future with this id, and copy its result to address.
        /// value is a Join.
        await_future = 5,
        /// Wait for the group with this id.
        await_group = 6,
    },
    /// Whether to stop waiting if the call is canceled.
    cancelable: u32 = 0,
    address: usize = 0,
    /// How long to wait, or -1 to wait forever.
    nanoseconds: i64 = -1,
    value: u32 = 0,
    /// A future's or group's. Go sets it for a new future.
    id: usize = 0,
    /// The rest is for starting tasks. This is the address of the token of
    /// the group to add it to, if any.
    token: usize = 0,
    entry: usize = 0,
    start: usize = 0,
    context: Bytes = .{},
    /// Its address is only for awaiting the future.
    result: Bytes = .{},

    const Bytes = extern struct { address: usize = 0, len: usize = 0, alignment: usize = 1 };

    /// What awaiting does before it waits.
    const Join = enum(u32) {
        nothing = 0,
        /// It cancels what it awaits.
        cancel = 1,
        /// The same, because this task is canceled.
        canceled = 2,
    };
};

const Reply = enum(u32) {
    done = 0,
    canceled = 1,
    timeout = 2,
    /// Zig must run the task's function itself, or fail.
    not_started = 3,
    /// This was canceled, and what it awaited used that up.
    passed_on = 4,
    /// This was canceled, and nothing has used that up.
    still_canceled = 5,
    /// Nothing in this call has the id.
    unknown = 6,
};

/// Returns to Go, which gets the request. When Go continues, this returns its
/// reply.
const pause: *const fn (request: *Request, info: *zigo.PanicInfo) callconv(.c) usize = @ptrCast(&pauseCode);

/// Saves the registers that a C function must not change, for the call
/// routine in io_*.s to restore, and returns from the last one that ran. Go's
/// stack can move in between, so its registers are from that one.
fn pauseCode() callconv(.naked) void {
    switch (builtin.cpu.arch) {
        .aarch64 => asm volatile (std.fmt.comptimePrint(
                \\ sub sp, sp, #160
                \\ stp x19, x20, [sp, #0]
                \\ stp x21, x22, [sp, #16]
                \\ stp x23, x24, [sp, #32]
                \\ stp x25, x26, [sp, #48]
                \\ stp x27, x28, [sp, #64]
                \\ stp x29, x30, [sp, #80]
                \\ stp d8, d9, [sp, #96]
                \\ stp d10, d11, [sp, #112]
                \\ stp d12, d13, [sp, #128]
                \\ stp d14, d15, [sp, #144]
                \\ mov x9, sp
                \\ str x9, [x1, #{d}]
                \\ ldr x9, [x1, #{d}]
                \\ ldr x10, [x1, #{d}]
                \\ ldr x30, [x1, #{d}]
                \\ ldr x29, [x1, #{d}]
                \\ ldr x28, [x1, #{d}]
                \\ mov sp, x9
                \\ mov x1, #{d}
                \\ br x10
            , .{
                layout.io_task_at,  layout.panic_go_sp, layout.panic_resume_pc, layout.panic_go_lr,
                layout.panic_go_fp, layout.panic_go_g,  layout.io_paused,
            }) ::: .{ .memory = true }),
        .x86_64 => asm volatile (std.fmt.comptimePrint(
                \\ pushq %%rbp
                \\ pushq %%rbx
                \\ pushq %%r12
                \\ pushq %%r13
                \\ pushq %%r14
                \\ pushq %%r15
                \\ movq %%rsp, {d}(%%rsi)
                \\ movq %%rdi, %%rax
                \\ movq {d}(%%rsi), %%rsp
                \\ movq {d}(%%rsi), %%r10
                \\ movq {d}(%%rsi), %%rbp
                \\ movl ${d}, %%edx
                \\ jmp *%%r10
            , .{
                layout.io_task_at, layout.panic_go_sp, layout.panic_resume_pc, layout.panic_go_fp, layout.io_paused,
            }) ::: .{ .memory = true }),
        else => @compileError("zigo: unsupported architecture"),
    }
}

/// Returns the Io for the call on this stack.
pub fn current() Io {
    return .{ .userdata = Task.here(), .vtable = &vtable };
}

const vtable: Io.VTable = blk: {
    @setEvalBranchQuota(100_000);
    var v: Io.VTable = undefined;
    for (@typeInfo(Io.VTable).@"struct".field_names, @typeInfo(Io.VTable).@"struct".field_types) |name, F| {
        @field(v, name) = if (@hasDecl(functions, name)) @field(functions, name) else unsupported(name, F);
    }
    for (@typeInfo(functions).@"struct".decl_names) |name| {
        if (!@hasField(Io.VTable, name)) @compileError("std.Io no longer has " ++ name ++ ", which zigo supports");
    }
    break :blk v;
};

/// The functions that zigo supports, by their names in Io.VTable.
const functions = struct {
    pub const crashHandler = Io.noCrashHandler;

    /// If enough tasks are running, or there is no stack for another, this
    /// runs the function now, so there is nothing to await or cancel.
    pub fn async(
        userdata: ?*anyopaque,
        result: []u8,
        result_alignment: std.mem.Alignment,
        context: []const u8,
        context_alignment: std.mem.Alignment,
        start: *const fn (context: *const anyopaque, result: *anyopaque) void,
    ) ?*Io.AnyFuture {
        const task: *Task = .get(userdata);
        if (spawnFuture(task, false, result.len, result_alignment, context, context_alignment, start)) |future| return future;
        const protection = task.protection;
        defer task.protection = protection;
        // If it was canceled, its result says so.
        start(context.ptr, result.ptr);
        return null;
    }

    pub fn concurrent(
        userdata: ?*anyopaque,
        result_len: usize,
        result_alignment: std.mem.Alignment,
        context: []const u8,
        context_alignment: std.mem.Alignment,
        start: *const fn (context: *const anyopaque, result: *anyopaque) void,
    ) Io.ConcurrentError!*Io.AnyFuture {
        return spawnFuture(.get(userdata), true, result_len, result_alignment, context, context_alignment, start) orelse
            error.ConcurrencyUnavailable;
    }

    pub fn await(userdata: ?*anyopaque, future: *Io.AnyFuture, result: []u8, _: std.mem.Alignment) void {
        awaitFuture(.get(userdata), future, result, false);
    }

    pub fn cancel(userdata: ?*anyopaque, future: *Io.AnyFuture, result: []u8, _: std.mem.Alignment) void {
        awaitFuture(.get(userdata), future, result, true);
    }

    /// Like async. A group ignores whether its functions were canceled, but
    /// awaiting it returns error.Canceled if the caller is. If this runs one
    /// now, there can be nothing to await, so this makes the caller's next
    /// function that can be canceled return it instead.
    pub fn groupAsync(
        userdata: ?*anyopaque,
        group: *Io.Group,
        context: []const u8,
        context_alignment: std.mem.Alignment,
        start: *const fn (context: *const anyopaque) void,
    ) void {
        const task: *Task = .get(userdata);
        if (spawnInGroup(task, false, group, context, context_alignment, start)) return;
        const protection = task.protection;
        const before = task.cancel.load(.monotonic);
        start(context.ptr);
        task.protection = protection;
        if (before != .acknowledged and task.cancel.load(.monotonic) == .acknowledged)
            task.cancel.store(.requested, .monotonic);
    }

    pub fn groupConcurrent(
        userdata: ?*anyopaque,
        group: *Io.Group,
        context: []const u8,
        context_alignment: std.mem.Alignment,
        start: *const fn (context: *const anyopaque) void,
    ) Io.ConcurrentError!void {
        if (!spawnInGroup(.get(userdata), true, group, context, context_alignment, start))
            return error.ConcurrencyUnavailable;
    }

    pub fn groupAwait(userdata: ?*anyopaque, group: *Io.Group, token: *anyopaque) Io.Cancelable!void {
        const task: *Task = .get(userdata);
        const reply = join(task, .{ .op = .await_group, .id = @intFromPtr(token) }, false);
        group.token.store(null, .release);
        if (reply != .done) return task.acknowledge();
    }

    pub fn groupCancel(userdata: ?*anyopaque, group: *Io.Group, token: *anyopaque) void {
        _ = join(.get(userdata), .{ .op = .await_group, .id = @intFromPtr(token) }, true);
        group.token.store(null, .release);
    }

    pub fn recancel(userdata: ?*anyopaque) void {
        const task: *Task = .get(userdata);
        if (task.cancel.load(.monotonic) != .acknowledged)
            @panic("recancel was called without error.Canceled");
        task.cancel.store(.requested, .monotonic);
    }

    pub fn swapCancelProtection(userdata: ?*anyopaque, new: Io.CancelProtection) Io.CancelProtection {
        const task: *Task = .get(userdata);
        defer task.protection = @backingInt(new);
        return @fromBackingInt(@intCast(task.protection));
    }

    pub fn checkCancel(userdata: ?*anyopaque) Io.Cancelable!void {
        const task: *Task = .get(userdata);
        // Only the first one pauses.
        if (task.watching != 0 or !task.cancelable()) return task.check();
        task.watching = 1;
        _ = try task.send(.{ .op = .watch });
    }

    pub fn futexWait(userdata: ?*anyopaque, ptr: *const u32, expected: u32, timeout: Io.Timeout) Io.Cancelable!void {
        const task: *Task = .get(userdata);
        var timer: Timer = .init(timeout);
        while (true) {
            const nanoseconds = timer.next();
            const reply = try task.send(.{
                .op = .wait,
                .address = @intFromPtr(ptr),
                .value = expected,
                .nanoseconds = nanoseconds,
            });
            if (reply != .timeout or timer.ended()) return;
        }
    }

    pub fn futexWaitUncancelable(userdata: ?*anyopaque, ptr: *const u32, expected: u32) void {
        _ = Task.get(userdata).sendUncancelable(.{ .op = .wait, .address = @intFromPtr(ptr), .value = expected });
    }

    pub fn futexWake(userdata: ?*anyopaque, ptr: *const u32, max_waiters: u32) void {
        if (max_waiters == 0) return;
        _ = Task.get(userdata).sendUncancelable(.{ .op = .wake, .address = @intFromPtr(ptr), .value = max_waiters });
    }

    pub fn sleep(userdata: ?*anyopaque, timeout: Io.Timeout) Io.Cancelable!void {
        const task: *Task = .get(userdata);
        var timer: Timer = .init(timeout);
        while (true) {
            _ = try task.send(.{ .op = .sleep, .nanoseconds = timer.next() });
            if (timer.ended()) return;
        }
    }

    pub fn now(_: ?*anyopaque, clock: Io.Clock) Io.Timestamp {
        return timeNow(clock);
    }

    pub fn clockResolution(_: ?*anyopaque, clock: Io.Clock) Io.Clock.ResolutionError!Io.Duration {
        // A call can continue on another thread, whose time is different.
        if (clock == .cpu_thread) return error.ClockUnavailable;
        var t: std.posix.timespec = undefined;
        return switch (std.posix.errno(std.posix.system.clock_getres(Io.Threaded.clockToPosix(clock), &t))) {
            .SUCCESS => .fromNanoseconds(Io.Threaded.nanosecondsFromPosix(&t)),
            .INVAL => error.ClockUnavailable,
            else => error.Unexpected,
        };
    }
};

/// The first function on a task's stack. result is null for one in a group.
fn taskEntry(start: *const anyopaque, context: *const anyopaque, result: ?*anyopaque) callconv(.c) void {
    if (result) |r| {
        const function: *const fn (*const anyopaque, *anyopaque) void = @ptrCast(@alignCast(start));
        function(context, r);
    } else {
        const function: *const fn (*const anyopaque) void = @ptrCast(@alignCast(start));
        function(context);
    }
}

/// Asks Go to start a task. Go copies the context before it continues this.
fn spawn(
    task: *Task,
    request: *Request,
    must: bool,
    context: []const u8,
    context_alignment: std.mem.Alignment,
    start: *const anyopaque,
) bool {
    request.op = .spawn;
    request.value = @intFromBool(must);
    request.entry = @intFromPtr(&taskEntry);
    request.start = @intFromPtr(start);
    request.context = .{
        .address = @intFromPtr(context.ptr),
        .len = context.len,
        .alignment = context_alignment.toByteUnits(),
    };
    const reply: Reply = @fromBackingInt(@intCast(pause(request, task.info())));
    if (reply == .unknown) panicUnknown();
    return reply == .done;
}

fn panicUnknown() noreturn {
    @panic("a std.Io future or group was used outside the call that it was for");
}

fn spawnFuture(
    task: *Task,
    must: bool,
    result_len: usize,
    result_alignment: std.mem.Alignment,
    context: []const u8,
    context_alignment: std.mem.Alignment,
    start: *const fn (context: *const anyopaque, result: *anyopaque) void,
) ?*Io.AnyFuture {
    var request: Request = .{
        .op = .spawn,
        .result = .{ .len = result_len, .alignment = result_alignment.toByteUnits() },
    };
    if (!spawn(task, &request, must, context, context_alignment, @ptrCast(start))) return null;
    return @ptrFromInt(request.id);
}

/// The group's token is its id. Tasks can add others to it at the same time,
/// even if it is empty, so Go sets the token while it has a lock.
fn spawnInGroup(
    task: *Task,
    must: bool,
    group: *Io.Group,
    context: []const u8,
    context_alignment: std.mem.Alignment,
    start: *const fn (context: *const anyopaque) void,
) bool {
    var request: Request = .{ .op = .spawn, .token = @intFromPtr(&group.token) };
    return spawn(task, &request, must, context, context_alignment, @ptrCast(start));
}

fn awaitFuture(task: *Task, future: *Io.AnyFuture, result: []u8, cancel: bool) void {
    const reply = join(task, .{
        .op = .await_future,
        .id = @intFromPtr(future),
        .result = .{ .address = @intFromPtr(result.ptr), .len = result.len },
    }, cancel);
    switch (reply) {
        // Its result says that it was canceled.
        .passed_on => task.cancel.store(.acknowledged, .monotonic),
        .still_canceled => task.cancel.store(.requested, .monotonic),
        else => {},
    }
}

/// Waits for tasks. If this task is canceled first, or cancel is set, that
/// cancels them, but it still waits for them.
fn join(task: *Task, request: Request, cancel: bool) Reply {
    var r = request;
    r.cancelable = @intFromBool(task.cancelable());
    const before: Request.Join = if (cancel) .cancel else if (task.isCanceled()) .canceled else .nothing;
    r.value = @backingInt(before);
    const reply: Reply = @fromBackingInt(@intCast(pause(&r, task.info())));
    if (reply == .unknown) panicUnknown();
    return reply;
}

/// Returns an allocator for m that the call's tasks can use at the same time.
/// Each task allocates from its own chunk, and only locks to add one to m,
/// which Go frees them all from. That does not pause, as code that allocates
/// does not expect to continue on another thread.
pub fn sharedAllocator(m: *Memory) std.mem.Allocator {
    const S = struct {
        /// What this task allocates from.
        fn own(context: *anyopaque) *Memory {
            const task = Task.here();
            return if (@intFromPtr(task) == task.root) @ptrCast(@alignCast(context)) else &task.chunk.memory;
        }

        fn alloc(context: *anyopaque, len: usize, alignment: std.mem.Alignment, _: usize) ?[*]u8 {
            const memory = own(context);
            return memory.take(len, alignment) orelse {
                const chunk = addChunk(@ptrCast(@alignCast(context)), len, alignment) orelse return null;
                memory.next = @intFromPtr(chunk) + @sizeOf(Memory.Chunk);
                memory.end = @intFromPtr(chunk) + chunk.size;
                return memory.take(len, alignment);
            };
        }

        /// Like what Memory's alloc does for one task.
        fn addChunk(all: *Memory, len: usize, alignment: std.mem.Alignment) ?*Memory.Chunk {
            const task = Task.here();
            const needed = std.math.add(usize, len, @sizeOf(Memory.Chunk) + alignment.toByteUnits()) catch return null;
            const size = @max(needed, Memory.min_chunk, task.chunk.size *| 2);
            const pages = std.heap.page_allocator.alignedAlloc(u8, .of(Memory.Chunk), size) catch return null;
            task.chunk.size = size;
            const chunk: *Memory.Chunk = @ptrCast(pages.ptr);
            const root: *Task = @ptrFromInt(task.root);
            while (root.memory_lock.swap(1, .acquire) != 0) std.atomic.spinLoopHint();
            chunk.* = .{ .previous = all.chunks, .size = size };
            all.chunks = chunk;
            root.memory_lock.store(0, .release);
            return chunk;
        }

        fn resize(context: *anyopaque, memory: []u8, alignment: std.mem.Alignment, new_len: usize, ra: usize) bool {
            return Memory.resize(own(context), memory, alignment, new_len, ra);
        }

        fn remap(context: *anyopaque, memory: []u8, alignment: std.mem.Alignment, new_len: usize, ra: usize) ?[*]u8 {
            return Memory.remap(own(context), memory, alignment, new_len, ra);
        }

        fn free(context: *anyopaque, memory: []u8, alignment: std.mem.Alignment, ra: usize) void {
            Memory.free(own(context), memory, alignment, ra);
        }
    };
    return .{ .ptr = m, .vtable = &.{ .alloc = S.alloc, .resize = S.resize, .remap = S.remap, .free = S.free } };
}

fn timeNow(clock: Io.Clock) Io.Timestamp {
    if (clock == .cpu_thread) return .zero;
    var t: std.posix.timespec = undefined;
    return switch (std.posix.errno(std.posix.system.clock_gettime(Io.Threaded.clockToPosix(clock), &t))) {
        .SUCCESS => Io.Threaded.timestampFromPosix(&t),
        else => .zero,
    };
}

/// How long is left of an Io.Timeout. Go's timers use the awake clock. Others
/// can get ahead of it, such as when the system is suspended, or someone sets
/// the time. So waits for those are short, and look at the clock after each.
const Timer = struct {
    end: ?Io.Clock.Timestamp,
    /// If end is null, how long to wait, or -1 to wait forever.
    duration: i64,

    /// The longest to wait without looking at another clock.
    const longest = std.time.ns_per_s;

    fn init(timeout: Io.Timeout) Timer {
        return switch (timeout) {
            .none => .{ .end = null, .duration = -1 },
            .duration => |d| switch (d.clock) {
                // Setting the time does not change how long is left.
                .awake, .real => .{ .end = null, .duration = clamp(d.raw.nanoseconds) },
                else => .{ .end = .{
                    .raw = .{ .nanoseconds = timeNow(d.clock).nanoseconds +| d.raw.nanoseconds },
                    .clock = d.clock,
                }, .duration = -1 },
            },
            .deadline => |end| .{ .end = end, .duration = -1 },
        };
    }

    /// Returns how long to wait now, or -1 to wait forever.
    fn next(t: *const Timer) i64 {
        const end = t.end orelse return t.duration;
        const left = t.remaining();
        return if (end.clock == .awake) left else @min(left, longest);
    }

    /// Whether it is over, after a wait for as long as next returned.
    fn ended(t: *const Timer) bool {
        return t.end == null or t.remaining() == 0;
    }

    fn remaining(t: *const Timer) i64 {
        const end = t.end.?;
        // It never changes, so there would be no end to it.
        if (end.clock == .cpu_thread) return 0;
        return clamp(end.raw.nanoseconds -| timeNow(end.clock).nanoseconds);
    }

    fn clamp(nanoseconds: i96) i64 {
        return @intCast(std.math.clamp(nanoseconds, 0, std.math.maxInt(i64)));
    }
};

/// Returns a function for what zigo does not support. It fails with
/// error.OperationUnsupported if it can. Otherwise, it panics: any other
/// error could mean something else, such as that there is no file.
fn unsupported(comptime name: []const u8, comptime Pointer: type) Pointer {
    if (name.len > max_name) @compileError(name ++ " is longer than max_name");
    const info = @typeInfo(@typeInfo(Pointer).pointer.child).@"fn";
    const P = info.param_types;
    const R = info.return_type.?;
    const S = struct {
        fn run() R {
            if (comptime canReturnUnsupported(R)) return error.OperationUnsupported;
            panicUnsupported(name);
        }
        fn call1(_: P[0].?) R {
            return run();
        }
        fn call2(_: P[0].?, _: P[1].?) R {
            return run();
        }
        fn call3(_: P[0].?, _: P[1].?, _: P[2].?) R {
            return run();
        }
        fn call4(_: P[0].?, _: P[1].?, _: P[2].?, _: P[3].?) R {
            return run();
        }
        fn call5(_: P[0].?, _: P[1].?, _: P[2].?, _: P[3].?, _: P[4].?) R {
            return run();
        }
        fn call6(_: P[0].?, _: P[1].?, _: P[2].?, _: P[3].?, _: P[4].?, _: P[5].?) R {
            return run();
        }
        fn call7(_: P[0].?, _: P[1].?, _: P[2].?, _: P[3].?, _: P[4].?, _: P[5].?, _: P[6].?) R {
            return run();
        }
    };
    return switch (P.len) {
        1 => S.call1,
        2 => S.call2,
        3 => S.call3,
        4 => S.call4,
        5 => S.call5,
        6 => S.call6,
        7 => S.call7,
        else => @compileError("zigo does not support std.Io's " ++ name ++ ", which has too many parameters"),
    };
}

/// The longest name of a function that zigo does not support.
const max_name = 64;

/// This is so that each function's message does not need all of it.
noinline fn panicUnsupported(name: []const u8) noreturn {
    const start = "zigo does not support std.Io's ";
    var message: [start.len + max_name]u8 = undefined;
    @memcpy(message[0..start.len], start);
    @memcpy(message[start.len..][0..name.len], name);
    @panic(message[0 .. start.len + name.len]);
}

fn canReturnUnsupported(comptime R: type) bool {
    const E = switch (@typeInfo(R)) {
        .error_union => |e| e.error_set,
        .error_set => R,
        else => return false,
    };
    for (@typeInfo(E).error_set.error_names orelse return true) |name| {
        if (std.mem.eql(u8, name, "OperationUnsupported")) return true;
    }
    return false;
}
