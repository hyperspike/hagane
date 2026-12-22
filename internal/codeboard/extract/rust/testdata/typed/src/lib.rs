use std::sync::Arc;

pub trait Backend {
    fn status(&self) -> u32;
}

pub struct Fake;

impl Backend for Fake {
    fn status(&self) -> u32 {
        0
    }
}

pub struct App;

impl App {
    pub fn inherent(&self) {}
}

impl Backend for Arc<App> {
    fn status(&self) -> u32 {
        1
    }
}

pub struct Daemon {
    pub flags: Flags,
}

impl Daemon {
    pub fn new() -> Result<Self, ()> {
        Ok(Daemon { flags: Flags {} })
    }
    pub fn run(&self) {}
    pub fn status(&self) -> u32 {
        2
    }
}

impl Backend for Daemon {
    fn status(&self) -> u32 {
        Daemon::status(self)
    }
}

pub struct Flags {}

impl Flags {
    pub fn resolve(&self) {}
}

pub fn through_dyn(backend: &dyn Backend) -> u32 {
    backend.status()
}

pub fn through_impl(backend: impl Backend) -> u32 {
    backend.status()
}

pub fn through_bound<B: Backend + Send>(b: &B) -> u32 {
    b.status()
}

pub fn through_arc(app: Arc<App>) {
    app.inherent();
}

pub fn built() -> Result<(), ()> {
    let d = Daemon::new()?;
    d.run();
    Ok(())
}

pub fn literal() {
    let f = Flags {};
    f.resolve();
}

pub fn fields(d: &Daemon) {
    d.flags.resolve();
}

pub fn rebound(d: &Daemon, o: Option<Daemon>) {
    match o {
        Some(d) => d.run(),
        None => {}
    }
    let _ = d;
}

pub struct Signer;

impl Signer {
    pub fn sign_once(&self) {}
}

pub fn external(key: &dyn rcgen::SigningKey) {
    key.sign_once();
}
