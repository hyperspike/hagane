use bus::VpnProxy;

async fn login(conn: &zbus::Connection) -> zbus::Result<()> {
    let proxy = VpnProxy::new(conn).await?;
    proxy.start_login().await?;
    Ok(())
}

fn main() {}
