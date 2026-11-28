const std = @import("std");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const util = b.dependency("util", .{});
    const cart_mod = b.createModule(.{
        .root_source_file = b.path("src/Cart.zig"),
        .target = target,
    });
    const shop = b.addModule("shop", .{
        .root_source_file = b.path("src/root.zig"),
        .imports = &.{
            .{ .name = "cart", .module = cart_mod },
            .{ .name = "util", .module = util.module("util") },
        },
    });
    const exe = b.addExecutable(.{
        .name = "shop",
        .root_module = b.createModule(.{
            .root_source_file = b.path("src/main.zig"),
            .target = target,
        }),
    });
    exe.root_module.addImport("shop", shop);
    b.installArtifact(exe);
}
