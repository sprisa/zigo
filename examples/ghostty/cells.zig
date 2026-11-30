//! A stream of a screen's cells. Reading one takes several calls to
//! libghostty-vt, so doing that here saves most of the calls from Go.
//!
//! zigo adds this file to the library: see -add in ghostty.go.
const std = @import("std");
const zigo = @import("zigo");

const gpa = std.heap.smp_allocator;

// From Ghostty's include/ghostty/vt.
const success = 0;
const out_of_space = -3;
const no_value = -4;
const Buffer = extern struct { ptr: ?[*]u8, cap: usize, len: usize };
const Rgb = extern struct { r: u8, g: u8, b: u8 };
const Handle = ?*anyopaque;
extern fn ghostty_render_state_get(state: Handle, data: c_int, out: *anyopaque) c_int;
extern fn ghostty_render_state_row_iterator_new(allocator: Handle, out: *Handle) c_int;
extern fn ghostty_render_state_row_iterator_free(iterator: Handle) void;
extern fn ghostty_render_state_row_iterator_next(iterator: Handle) bool;
extern fn ghostty_render_state_row_get(iterator: Handle, data: c_int, out: *anyopaque) c_int;
extern fn ghostty_render_state_row_cells_new(allocator: Handle, out: *Handle) c_int;
extern fn ghostty_render_state_row_cells_free(cells: Handle) void;
extern fn ghostty_render_state_row_cells_next(cells: Handle) bool;
extern fn ghostty_render_state_row_cells_get(cells: Handle, data: c_int, out: *anyopaque) c_int;
const state_row_iterator = 4;
const row_cells = 3;
const cell_background = 5;
const cell_foreground = 6;
const cell_text = 9;

const Cell = struct {
    /// The character and any that combine with it, or "" for an empty cell.
    text: []const u8,
    x: u16,
    y: u16,
    /// 0xRRGGBB, or -1 for the default color.
    foreground: i32,
    background: i32,
};

const Cells = struct {
    rows: Handle = null,
    cells: Handle = null,
    in_row: bool = false,
    x: u16 = 0,
    y: u16 = 0,
    text: []u8 = &.{},

    pub fn next(c: *Cells) !?Cell {
        while (!c.in_row or !ghostty_render_state_row_cells_next(c.cells)) {
            if (!ghostty_render_state_row_iterator_next(c.rows)) {
                c.in_row = false;
                return null;
            }
            try check(ghostty_render_state_row_get(c.rows, row_cells, @ptrCast(&c.cells)));
            if (c.in_row) c.y += 1;
            c.in_row = true;
            c.x = 0;
        }
        defer c.x += 1;
        return .{
            .text = try c.readText(),
            .x = c.x,
            .y = c.y,
            .foreground = try c.color(cell_foreground),
            .background = try c.color(cell_background),
        };
    }

    fn readText(c: *Cells) ![]const u8 {
        while (true) {
            var buf: Buffer = .{ .ptr = c.text.ptr, .cap = c.text.len, .len = 0 };
            const result = ghostty_render_state_row_cells_get(c.cells, cell_text, &buf);
            if (result != out_of_space) {
                try check(result);
                return c.text[0..buf.len];
            }
            // It has many combining characters.
            c.text = try gpa.realloc(c.text, buf.len);
        }
    }

    fn color(c: *Cells, data: c_int) !i32 {
        var rgb: Rgb = undefined;
        const result = ghostty_render_state_row_cells_get(c.cells, data, &rgb);
        if (result == no_value) return -1;
        try check(result);
        return @as(i32, rgb.r) << 16 | @as(i32, rgb.g) << 8 | rgb.b;
    }
};

fn check(result: c_int) !void {
    if (result != success) return error.GhosttyError;
}

fn create(state: Handle) !*Cells {
    const c = try gpa.create(Cells);
    c.* = .{};
    errdefer cells_free(c);
    c.text = try gpa.alloc(u8, 64);
    try check(ghostty_render_state_row_iterator_new(null, &c.rows));
    try check(ghostty_render_state_row_cells_new(null, &c.cells));
    try check(ghostty_render_state_get(state, state_row_iterator, @ptrCast(&c.rows)));
    return c;
}

/// Makes a stream of a render state's cells. Returns whether it succeeded.
export fn cells_new(state: Handle, out: **Cells) bool {
    out.* = create(state) catch return false;
    return true;
}

export fn cells_free(c: *Cells) void {
    ghostty_render_state_row_cells_free(c.cells);
    ghostty_render_state_row_iterator_free(c.rows);
    gpa.free(c.text);
    gpa.destroy(c);
}

comptime {
    zigo.stream("read_cells", Cells, .{});
}
