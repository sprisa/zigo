//! An example of a library whose Go API is partly handwritten. A pub
//! declaration whose name starts with an underscore is private in Go: only
//! the package's own Go code, words.go, can use it.
const std = @import("std");

/// How many words a text has.
pub const Counts = struct {
    words: u64 = 0,
    /// Words that are all digits.
    numbers: u64 = 0,
    /// The length of the longest word.
    longest: u64 = 0,
};

const Mode = enum { words, lines };

/// How to count.
pub const _Options = struct {
    mode: _Mode,
    /// Words longer than max are not counted.
    limit: struct { max: ?u64 },
};

/// What to count.
pub const _Mode = Mode;

/// Counts the words in text, or its lines.
pub fn _count(text: []const u8, options: _Options) Counts {
    var counts: Counts = .{};
    var parts = switch (options.mode) {
        .words => std.mem.tokenizeAny(u8, text, " \t\r\n"),
        .lines => std.mem.tokenizeAny(u8, text, "\n"),
    };
    while (parts.next()) |part| {
        if (options.limit.max) |max| if (part.len > max) continue;
        counts.words += 1;
        counts.longest = @max(counts.longest, part.len);
        for (part) |c| {
            if (!std.ascii.isDigit(c)) break;
        } else counts.numbers += 1;
    }
    return counts;
}

/// Returns the mode that counts what text has most of.
pub fn _bestMode(text: []const u8) _Mode {
    return if (std.mem.countScalar(u8, text, '\n') > std.mem.countScalar(u8, text, ' ')) .lines else .words;
}

/// The version of the rules that count words.
pub fn version() u32 {
    return 1;
}
