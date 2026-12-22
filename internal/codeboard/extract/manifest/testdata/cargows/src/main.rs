use serde::Serialize;

fn main() {
    core_lib::parse("1");
    let _ = unsafe { libc::getpid() };
}
