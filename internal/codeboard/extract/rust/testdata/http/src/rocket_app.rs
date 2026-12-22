#[get("/files/<path..>")]
fn files(path: PathBuf) {}

#[post("/users/<id>")]
fn create_user(id: u64) {}
