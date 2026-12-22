use shop_cart::{inner, Cart, Item};

macro_rules! log {
    ($e:expr) => {
        println!("{}", $e)
    };
}

fn main() {
    let mut cart = Cart::new();
    cart.add(Item::new(250)).add(Item::new(100));
    log!(checkout(&cart));
    let _ = inner::helper();
}

fn checkout(c: &Cart) -> u64 {
    c.total()
}
