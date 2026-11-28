//! Prices.
const std = @import("std");
const Item = @import("item.zig").Item;

/// Quotes prices at a rate.
pub const Pricer = struct {
    rate: u64,

    /// How a rate applies.
    pub const Mode = enum(u8) {
        flat,
        percent,

        pub fn label(self: Mode) []const u8 {
            return @tagName(self);
        }
    };

    const Inner = struct {
        pub fn deep() void {
            helper();
        }
        fn helper() void {}
    };

    pub fn init() Pricer {
        return .{ .rate = rate() };
    }

    pub fn quote(self: Pricer, cents: u64) u64 {
        Inner.deep();
        return applyRate(cents, self.rate);
    }
};

pub const Failure = error{ Unpriced, Negative };

pub var calls: u32 = 0;

const banner = @embedFile("banner.txt");

/// The price of an item.
pub fn price(item: Item) u64 {
    const p = Pricer.init();
    return p.quote(item.cents);
}

fn applyRate(cents: u64, r: u64) u64 {
    return cents * r;
}

fn rate() u64 {
    const s = std.posix.getenv("SHOP_RATE") orelse return 1;
    return std.fmt.parseInt(u64, s, 10) catch 1;
}

/// A list of T.
pub fn List(comptime T: type) type {
    return struct {
        const Self = @This();
        items: []T,

        pub fn first(self: Self) T {
            return self.at(0);
        }

        fn at(self: Self, i: usize) T {
            return self.items[i];
        }
    };
}

test "List.first" {
    const l = List(u64){ .items = &.{} };
    _ = l.first();
}
