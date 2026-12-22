const shop = @import("shop");

pub fn main() !void {
    var cart = shop.Cart.init();
    try cart.add(.{ .cents = 3 });
    _ = run(cart.pricer);
}

fn run(p: anytype) u64 {
    p.items.deinit();
    p.recompute();
    return p.quote(1);
}
