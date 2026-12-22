use zbus::interface;

pub struct Service;

#[interface(name = "com.example.Vpn1")]
impl Service {
    #[zbus(out_args("link", "code"))]
    async fn start_login(&self) -> (String, String) {
        (String::new(), String::new())
    }

    #[zbus(name = "Reconnect")]
    async fn reconnect_now(&self) {}

    #[zbus(property)]
    async fn connected(&self) -> bool {
        true
    }

    #[zbus(signal)]
    async fn changed(&self) -> zbus::Result<()>;
}

fn main() {}
