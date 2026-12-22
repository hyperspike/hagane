pub fn add(a: u32, b: u32) u32 {
    return a + b;
}

pub fn total(xs: []const u32) u32 {
    var t: u32 = 0;
    for (xs) |x| t = add(t, x);
    return t;
}

test total {
    _ = total(&.{});
}
