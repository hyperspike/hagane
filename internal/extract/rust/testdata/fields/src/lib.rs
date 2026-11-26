/// A counter.
pub struct Counter {
    /// Current count.
    pub count: u32,
    len: usize,
    pub tag: Tag,
}

pub enum Tag {
    Plain,
    Labeled(String),
    Weighted { weight: u8 },
}

pub struct Pair(u8, u8);

impl Counter {
    pub fn new() -> Self {
        Self { count: 0, len: 0, tag: Tag::Plain }
    }

    pub fn len(&self) -> usize {
        self.len
    }

    pub fn bump(&mut self) {
        self.count += 1;
        if self.len() > 3 {
            self.tag = Tag::Labeled(String::new());
        }
    }
}

pub fn make() -> Counter {
    let len = 2;
    Counter { count: 1, len, tag: Tag::Weighted { weight: 1 } }
}
