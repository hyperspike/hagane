pub fn format(cents: u64) -> String {
    std::format!("{}.{:02}", cents / 100, cents % 100)
}

pub fn cents(n: u64) -> u64 {
    n * 100
}
