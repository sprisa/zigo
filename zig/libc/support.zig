//! Replaces the libc functions that do not suit a library inside a Go
//! process. zigo links this before libc, so these definitions win.
const std = @import("std");
const linux = std.os.linux;

comptime {
    _ = @import("malloc.zig");
}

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

export fn abort() noreturn {
    raisePanic("C code called abort", .{});
}

export fn exit(code: c_int) noreturn {
    raisePanic("C code called exit({d})", .{code});
}

export fn _Exit(code: c_int) noreturn {
    raisePanic("C code called _Exit({d})", .{code});
}

export fn _exit(code: c_int) noreturn {
    raisePanic("C code called _exit({d})", .{code});
}

export fn __assert_fail(expr: [*:0]const u8, file: [*:0]const u8, line: c_int, func: [*:0]const u8) noreturn {
    raisePanic("C assertion failed: {s} ({s}:{d}: {s})", .{ expr, file, line, func });
}

// libc's thread IDs are zigo's stack IDs, not the kernel's.

export fn raise(signal: c_int) c_int {
    raisePanic("C code called raise({d})", .{signal});
}

export fn gettid() c_int {
    return linux.gettid();
}
