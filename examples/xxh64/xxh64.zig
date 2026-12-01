//! XXH64, the 64-bit version of xxHash, as specified at
//! https://github.com/Cyan4973/xxHash/blob/dev/doc/xxhash_spec.md.
const std = @import("std");
const rotl = std.math.rotl;

const prime1 = 0x9e3779b185ebca87;
const prime2 = 0xc2b2ae3d27d4eb4f;
const prime3 = 0x165667b19e3779f9;
const prime4 = 0x85ebca77c2b2ae63;
const prime5 = 0x27d4eb2f165667c5;

const Lanes = [4]u64;

/// What has been hashed so far. The last total % 32 bytes are at the start of
/// buffer, and lanes has the rest.
pub const State = extern struct {
    lanes: Lanes,
    total: u64,
    buffer: [32]u8,
};

/// Returns the hash of data, with a seed of zero. This is a fast call, which
/// holds up the garbage collector, so data must be short.
pub fn hash(data: []const u8) u64 {
    var h: u64 = prime5;
    var rest = data;
    if (data.len >= 32) {
        var lanes = start(0);
        rest = addBlocks(&lanes, data);
        h = merge(lanes);
    }
    return addTail(h +% data.len, rest.ptr, rest.len);
}

/// Makes state ready to hash something else.
pub fn reset(state: *State, seed: u64) void {
    state.* = .{ .lanes = start(seed), .total = 0, .buffer = @splat(0) };
}

/// Adds data to state, as a fast call, so data must be short.
pub fn update(state: *State, data: []const u8) void {
    var rest = data;
    const used: usize = @intCast(state.total % 32);
    state.total +%= data.len;
    if (used != 0) {
        const free = state.buffer[used..];
        if (rest.len < free.len) {
            @memcpy(free[0..rest.len], rest);
            return;
        }
        @memcpy(free, rest[0..free.len]);
        rest = rest[free.len..];
        _ = addBlocks(&state.lanes, &state.buffer);
    }
    rest = addBlocks(&state.lanes, rest);
    @memcpy(state.buffer[0..rest.len], rest);
}

/// Returns the hash of everything added to state, which can still have more
/// added to it.
pub fn finish(state: *const State) u64 {
    // With fewer than 32 bytes, this lane is still the seed.
    const h = if (state.total >= 32) merge(state.lanes) else state.lanes[2] +% prime5;
    return addTail(h +% state.total, &state.buffer, @intCast(state.total % 32));
}

inline fn start(seed: u64) Lanes {
    return .{ seed +% prime1 +% prime2, seed +% prime2, seed, seed -% prime1 };
}

/// Adds every whole block of 32 bytes in data, and returns the rest of it.
inline fn addBlocks(lanes: *Lanes, data: []const u8) []const u8 {
    var a, var b, var c, var d = lanes.*;
    var rest = data;
    while (rest.len >= 32) : (rest = rest[32..]) {
        a = round(a, read(u64, rest[0..8]));
        b = round(b, read(u64, rest[8..16]));
        c = round(c, read(u64, rest[16..24]));
        d = round(d, read(u64, rest[24..32]));
    }
    lanes.* = .{ a, b, c, d };
    return rest;
}

inline fn merge(lanes: Lanes) u64 {
    const a, const b, const c, const d = lanes;
    var h = rotl(u64, a, 1) +% rotl(u64, b, 7) +% rotl(u64, c, 12) +% rotl(u64, d, 18);
    inline for (.{ a, b, c, d }) |lane| h = (h ^ round(0, lane)) *% prime1 +% prime4;
    return h;
}

/// Adds the last len bytes, which are fewer than 32. Each bit of len says
/// whether there is another piece of that size, so this needs no loop, and
/// zigo can prove that finish is short enough for fast calls.
inline fn addTail(hashed: u64, tail: [*]const u8, len: usize) u64 {
    var h = hashed;
    var p = tail;
    if (len & 16 != 0) {
        h = addWord(addWord(h, p[0..8]), p[8..16]);
        p += 16;
    }
    if (len & 8 != 0) {
        h = addWord(h, p[0..8]);
        p += 8;
    }
    if (len & 4 != 0) {
        h = rotl(u64, h ^ read(u32, p[0..4]) *% prime1, 23) *% prime2 +% prime3;
        p += 4;
    }
    if (len & 2 != 0) {
        h = addByte(addByte(h, p[0]), p[1]);
        p += 2;
    }
    if (len & 1 != 0) h = addByte(h, p[0]);

    h = (h ^ h >> 33) *% prime2;
    h = (h ^ h >> 29) *% prime3;
    return h ^ h >> 32;
}

inline fn addWord(h: u64, word: *const [8]u8) u64 {
    return rotl(u64, h ^ round(0, read(u64, word)), 27) *% prime1 +% prime4;
}

inline fn addByte(h: u64, byte: u8) u64 {
    return rotl(u64, h ^ byte *% @as(u64, prime5), 11) *% prime1;
}

inline fn round(lane: u64, word: u64) u64 {
    return rotl(u64, lane +% word *% prime2, 31) *% prime1;
}

inline fn read(comptime T: type, bytes: *const [@sizeOf(T)]u8) u64 {
    return std.mem.readInt(T, bytes, .little);
}
