//! Settings from the environment.
use std::env;

pub fn url() -> String {
    env::var("APP_URL").unwrap_or_default()
}

pub fn token() -> Option<std::ffi::OsString> {
    std::env::var_os("APP_TOKEN")
}

pub const BUILT_WITH: &str = env!("CARGO_PKG_VERSION");

pub fn optional() -> Option<&'static str> {
    option_env!("APP_BUILD_TAG")
}

pub fn export() {
    unsafe { env::set_var("APP_CHILD", "1") };
}

pub fn computed(name: &str) -> Option<String> {
    env::var(name).ok()
}
