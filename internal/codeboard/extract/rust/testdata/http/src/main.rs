mod actix_app;
mod api;
mod client;
mod handlers;
mod rocket_app;

use axum::{routing::get, Router};

fn app() -> Router {
    Router::new()
        .route("/health", get(handlers::health))
        .nest("/api", api::routes())
}

fn main() {
    let _ = app();
}
