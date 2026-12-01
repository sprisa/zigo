//! The std.Io that zigo gives to functions that take one.
//!
//! To wait, Zig code pauses: it saves its registers on its stack, and returns
//! to Go with a request, as if the call had ended. Go waits as it does for
//! anything else, without holding a thread, and then continues the Zig code,
//! maybe on another thread. io_native.go has the other half of this.
const std = @import("std");
const builtin = @import("builtin");
const zigo = @import("../zigo.zig");
const layout = @import("../layout.zig");
const Io = std.Io;

/// A call that has an Io. It is in the panic record, and io_native.go has
/// the same struct.
const Task = extern struct {
    /// Zig's stack pointer while it is paused.
    sp: usize,
    /// Go can change none to requested at any time.
    cancel: std.atomic.Value(Cancel),
    /// Whether the call has not ended.
    active: u32,
    /// Only Zig uses these.
    protection: u32,
    watching: u32,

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
        if (userdata != @as(?*anyopaque, @ptrCast(task)) or task.active == 0)
            @panic("a std.Io was used outside the call that it was for");
        return task;
    }

    /// Returns where the task of the call on this stack is.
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

    /// Returns error.Canceled if Go has asked for it, which it only does
    /// after a request to watch.
    fn check(task: *Task) Io.Cancelable!void {
        if (task.protection == 0 and task.cancel.load(.monotonic) == .requested) return task.acknowledge();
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
    },
    /// Whether to stop waiting if the call is canceled.
    cancelable: u32 = 0,
    address: usize = 0,
    /// How long to wait, or -1 to wait forever.
    nanoseconds: i64 = -1,
    value: u32 = 0,
};

const Reply = enum(u32) {
    done = 0,
    canceled = 1,
    timeout = 2,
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

    /// Runs the function now, so there is nothing to await or cancel.
    pub fn async(
        userdata: ?*anyopaque,
        result: []u8,
        _: std.mem.Alignment,
        context: []const u8,
        _: std.mem.Alignment,
        start: *const fn (context: *const anyopaque, result: *anyopaque) void,
    ) ?*Io.AnyFuture {
        const task: *Task = .get(userdata);
        const protection = task.protection;
        defer task.protection = protection;
        // If it was canceled, its result says so.
        start(context.ptr, result.ptr);
        return null;
    }
    pub const concurrent = Io.failingConcurrent;
    pub const await = Io.unreachableAwait;
    pub const cancel = Io.unreachableCancel;

    /// Runs the function now. A group ignores whether its functions were
    /// canceled. If the group's own functions could run later, awaiting them
    /// would return error.Canceled instead, so this makes the next function
    /// that can be canceled return it.
    pub fn groupAsync(
        userdata: ?*anyopaque,
        _: *Io.Group,
        context: []const u8,
        _: std.mem.Alignment,
        start: *const fn (context: *const anyopaque) void,
    ) void {
        const task: *Task = .get(userdata);
        const protection = task.protection;
        const before = task.cancel.load(.monotonic);
        start(context.ptr);
        task.protection = protection;
        if (before != .acknowledged and task.cancel.load(.monotonic) == .acknowledged)
            task.cancel.store(.requested, .monotonic);
    }
    pub const groupConcurrent = Io.failingGroupConcurrent;
    pub const groupAwait = Io.unreachableGroupAwait;
    pub const groupCancel = Io.unreachableGroupCancel;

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
