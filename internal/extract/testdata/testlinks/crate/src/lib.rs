pub fn parse_url(s: &str) -> bool { !s.is_empty() }

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_url_works() { assert!(parse_url("x")); }

    #[tokio::test]
    async fn fetches() {}

    fn helper() {}
}
