const std = @import("std");

// zigo only uses this file for the modules that lib/inventory.zig imports.
// Other Zig programs can build the library with it.
pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});

    const checks = b.createModule(.{ .root_source_file = b.path("shared/checks.zig") });
    const prices = b.createModule(.{ .root_source_file = b.path("shared/prices.zig") });
    prices.addImport("checks", checks);

    const inventory = b.createModule(.{
        .root_source_file = b.path("lib/inventory.zig"),
        .target = target,
        .optimize = optimize,
    });
    inventory.addImport("prices", prices);
    b.installArtifact(b.addLibrary(.{ .name = "inventory", .root_module = inventory }));
}
