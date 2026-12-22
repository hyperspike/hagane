use zbus::proxy;

#[proxy(
    interface = "com.example.Vpn1",
    default_service = "com.example.Vpn1",
    default_path = "/com/example/Vpn1"
)]
pub trait Vpn {
    fn start_login(&self) -> zbus::Result<(String, String)>;

    #[zbus(name = "Reconnect")]
    fn reconnect(&self) -> zbus::Result<()>;

    #[zbus(property)]
    fn connected(&self) -> zbus::Result<bool>;

    #[zbus(signal)]
    fn changed(&self) -> zbus::Result<()>;
}

/// A proxy for an interface nothing here serves.
#[proxy(interface = "org.freedesktop.NetworkManager")]
pub trait Nm {
    fn activate(&self) -> zbus::Result<()>;
}
