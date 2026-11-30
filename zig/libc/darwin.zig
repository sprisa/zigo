//! Replaces the libSystem functions that do not suit a library inside a Go
//! process, on macOS. zigo links this into the library, so these definitions
//! win. libSystem's own code does not use them.
const std = @import("std");

// Code here has no panic handler to report to.
pub const panic = std.debug.no_panic;

/// Raises a Go panic. In zigo.zig.
extern fn zigo_raise(message: [*]const u8, len: usize) noreturn;

fn raisePanic(comptime format: []const u8, args: anytype) noreturn {
    var buf: [512]u8 = undefined;
    const message = std.fmt.bufPrint(&buf, format, args) catch &buf;
    zigo_raise(message.ptr, message.len);
}

// These would end the whole Go process.

fn abort() callconv(.c) noreturn {
    raisePanic("C code called abort", .{});
}

fn exit(code: c_int) callconv(.c) noreturn {
    raisePanic("C code called exit({d})", .{code});
}

fn exitC99(code: c_int) callconv(.c) noreturn {
    raisePanic("C code called _Exit({d})", .{code});
}

fn exitNow(code: c_int) callconv(.c) noreturn {
    raisePanic("C code called _exit({d})", .{code});
}

fn raiseSignal(signal: c_int) callconv(.c) c_int {
    raisePanic("C code called raise({d})", .{signal});
}

fn assertFailed(func: ?[*:0]const u8, file: [*:0]const u8, line: c_int, expr: [*:0]const u8) callconv(.c) noreturn {
    raisePanic("C assertion failed: {s} ({s}:{d}: {s})", .{ expr, file, line, func orelse "?" });
}

/// Go moves calls between threads, and only calls from Go have a Zig stack.
fn createThread(_: ?*anyopaque, _: ?*const anyopaque, _: ?*const anyopaque, _: ?*anyopaque) callconv(.c) c_int {
    return @backingInt(std.c.E.NOSYS);
}

comptime {
    // Hidden, so that the linker leaves out those that nothing uses.
    for (.{
        .{ "abort", &abort },
        .{ "exit", &exit },
        .{ "_Exit", &exitC99 },
        .{ "_exit", &exitNow },
        .{ "raise", &raiseSignal },
        .{ "__assert_rtn", &assertFailed },
        .{ "pthread_create", &createThread },
    }) |f| @export(f[1], .{ .name = f[0], .visibility = .hidden });
}
