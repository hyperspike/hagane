use json::Value;

pub fn parse(s: &str) -> Value {
    json::from_str(s).unwrap()
}
