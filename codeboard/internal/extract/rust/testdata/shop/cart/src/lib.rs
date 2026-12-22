//! Shopping carts.
pub mod item;
mod money;

pub use item::Item;
use crate::money::format;

/// A cart of items.
#[derive(Debug, Default)]
pub struct Cart {
    items: Vec<Item>,
}

pub trait Priced: std::fmt::Debug {
    fn price(&self) -> u64;

    fn label(&self) -> String {
        format(self.price())
    }
}

impl Cart {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn add(&mut self, item: Item) -> &mut Self {
        // NOTE: no deduplication.
        self.items.push(item);
        self
    }

    pub fn total(&self) -> u64 {
        self.items.iter().map(|i| i.price()).sum()
    }
}

impl std::fmt::Display for Cart {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}", format(self.total()))
    }
}

pub mod inner {
    pub fn helper() -> u64 {
        super::money::cents(1)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn adds() {
        let mut c = Cart::new();
        c.add(Item::new(5));
        assert_eq!(c.total(), 5);
    }
}
