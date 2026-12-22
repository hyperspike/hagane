use actix_web::{get, route, web, Responder};

#[get("/orders/{id}")]
async fn get_order() -> impl Responder {
    ""
}

#[route("/orders", method = "POST", method = "PUT")]
async fn upsert_order() -> impl Responder {
    ""
}

async fn list_stock() -> impl Responder {
    ""
}

pub fn config(cfg: &mut web::ServiceConfig) {
    cfg.service(web::scope("/shop").service(get_order).service(upsert_order))
        .route("/stock", web::get().to(list_stock));
}
