use axum::{
    routing::{get, post},
    Router,
};

use crate::handlers;

pub fn routes() -> Router {
    let v1 = Router::new()
        .route("/pets/{id}", get(handlers::get_pet).delete(handlers::delete_pet))
        .route("/pets", post(handlers::create_pet));
    Router::new().nest("/v1", v1).route("/legacy/:id", get(handlers::get_pet))
}
