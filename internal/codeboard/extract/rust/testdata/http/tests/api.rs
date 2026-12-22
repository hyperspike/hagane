#[tokio::test]
async fn deletes_a_pet() {
    let req = Request::builder().method("DELETE").uri("/api/v1/pets/3").body(Body::empty()).unwrap();
}

#[actix_web::test]
async fn creates_an_order() {
    let req = test::TestRequest::post().uri("/shop/orders").to_request();
}
