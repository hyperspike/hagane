use crate::Priced;

#[derive(Debug)]
pub struct Item {
    cents: u64,
}

impl Item {
    pub fn new(cents: u64) -> Item {
        Item { cents }
    }
}

impl Priced for Item {
    fn price(&self) -> u64 {
        self.cents
    }
}
