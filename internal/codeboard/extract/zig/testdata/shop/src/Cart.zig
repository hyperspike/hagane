//! A shopping cart.
const std = @import("std");
const pricing = @import("pricing.zig");
const util = @import("util");
const Item = @import("item.zig").Item;
const rates = @import("rates.zon");
const Pricer = pricing.Pricer;
const Cart = @This();

/// The cart's items.
items: std.ArrayList(Item),
total_cents: u64 = 0,
pricer: Pricer,

/// An empty cart.
pub fn init() Cart {
    return .{ .items = .empty, .pricer = Pricer.init() };
}

/// Adds an item.
pub fn add(self: *Cart, item: Item) !void {
    try self.items.append(item);
    self.total_cents += pricing.price(item);
    self.recompute();
    _ = util.clamp(self.total_cents, 0, rates.max);
}

fn recompute(self: *Cart) void {
    self.total_cents = self.pricer.quote(self.total_cents);
}

test "add updates the total" {
    var c = Cart.init();
    try c.add(.{ .cents = 5 });
    try std.testing.expect(c.total_cents == 5);
}

test recompute {
    var c = init();
    c.recompute();
}
