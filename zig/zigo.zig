//! zigo's Zig side. The zigo command builds every library with this module:
//! its panic handler and options are installed in the root module it
//! generates, so library code is plain Zig with `export fn`.
//!
//! Library code can `@import("zigo")` for the String and Slice parameter
//! types, which arrive from Go as strings and slices.
const std = @import("std");
const builtin = @import("builtin");

/// A Go string, passed by value. Zig must not write through it, and must not
/// keep it after the call returns.
pub const String = extern struct {
    ptr: [*]const u8,
    len: usize,

    pub fn slice(s: String) []const u8 {
        return s.ptr[0..s.len];
    }
};

/// A Go slice of T, passed by value. Zig may read and write its elements, and
/// must not keep it after the call returns.
pub fn Slice(comptime T: type) type {
    return extern struct {
        ptr: [*]T,
        len: usize,

        pub fn slice(s: @This()) []T {
            return s.ptr[0..s.len];
        }
    };
}

/// A Go []byte.
pub const Bytes = Slice(u8);

pub const std_options: std.Options = .{
    // Go owns signal handling and each thread's signal stack.
    .enable_segfault_handler = false,
    .signal_stack_size = null,
};

pub const panic = std.debug.FullPanic(onPanic);

fn onPanic(message: []const u8, first_trace_addr: ?usize) noreturn {
    _ = first_trace_addr;
    raise(message);
}

// Without libc or Zig's program startup, nothing provides getauxval, which
// parts of std call for the page size. Go's loader writes the real page size
// into zigo_page_size.
export var zigo_page_size: usize = 4096;

fn getauxval(kind: usize) callconv(.c) usize {
    const AT_PAGESZ = 6;
    return if (kind == AT_PAGESZ) zigo_page_size else 0;
}

comptime {
    @export(&getauxval, .{ .name = "getauxval", .linkage = .weak, .visibility = .hidden });
}

/// "zigopanc": marks the panic record the call routine writes.
pub const panic_magic: u64 = 0x7a69676f70616e63;
pub const max_trace = 32;
pub const max_message = 1024;

/// The panic record at the top of each Zig stack. Must match the layout the
/// call routine writes (call_linux_*.s) and Go reads (panic.go).
pub const PanicInfo = extern struct {
    /// A frame record ending the frame-pointer chain: next = 0, return = 0.
    record: [2]usize,
    magic: u64,
    go_sp: usize,
    resume_pc: usize,
    go_lr: usize,
    go_fp: usize,
    message_len: usize,
    trace_len: usize,
    trace: [max_trace]usize,
    message: [max_message]u8,
};

comptime {
    std.debug.assert(@offsetOf(PanicInfo, "message_len") == 56);
    std.debug.assert(@offsetOf(PanicInfo, "trace") == 72);
    std.debug.assert(@offsetOf(PanicInfo, "message") == 328);
    std.debug.assert(@sizeOf(PanicInfo) <= 2048);
}

/// Report a panic to Go: walk the frame pointers up to the call routine's
/// PanicInfo, save the message and return addresses there, and jump back
/// into Go, which raises a Go panic with them. Never returns to Zig.
pub fn raise(message: []const u8) noreturn {
    var trace: [max_trace]usize = undefined;
    var n: usize = 0;
    var fp = @frameAddress();
    const info: *PanicInfo = while (true) {
        // Not called through zigo, or a corrupt frame chain.
        if (fp == 0 or fp % @alignOf(usize) != 0) @trap();
        const frame: [*]const usize = @ptrFromInt(fp);
        if (frame[0] == 0 and frame[1] == 0 and frame[2] == panic_magic) break @ptrFromInt(fp);
        if (n < trace.len) {
            trace[n] = frame[1];
            n += 1;
        }
        fp = frame[0];
    };
    const len = @min(message.len, info.message.len);
    @memcpy(info.message[0..len], message[0..len]);
    info.message_len = len;
    @memcpy(info.trace[0..n], trace[0..n]);
    info.trace_len = n;
    resumeGo(info);
}

/// Restore Go's stack pointer, frame pointer and return address, and jump to
/// the call routine's resume point with result 0 and panicked = 1.
fn resumeGo(info: *const PanicInfo) noreturn {
    switch (builtin.cpu.arch) {
        .aarch64 => asm volatile (
            \\ mov sp, x9
            \\ mov x29, x10
            \\ mov x30, x11
            \\ br x12
            :
            : [sp] "{x9}" (info.go_sp),
              [fp] "{x10}" (info.go_fp),
              [lr] "{x11}" (info.go_lr),
              [pc] "{x12}" (info.resume_pc),
              [r] "{x0}" (@as(usize, 0)),
              [p] "{x1}" (@as(usize, 1)),
            : .{ .memory = true }),
        .x86_64 => asm volatile (
            \\ mov %%r8, %%rsp
            \\ mov %%r9, %%rbp
            \\ jmp *%%r10
            :
            : [sp] "{r8}" (info.go_sp),
              [fp] "{r9}" (info.go_fp),
              [pc] "{r10}" (info.resume_pc),
              [r] "{rax}" (@as(usize, 0)),
              [p] "{rdx}" (@as(usize, 1)),
            : .{ .memory = true }),
        else => @compileError("zigo: unsupported architecture"),
    }
    unreachable;
}
