pub async fn fetch_pet(client: &reqwest::Client, base_url: &str, id: u64) {
    let _ = client.get(format!("{}/api/v1/pets/{}", base_url, id)).send().await;
}

pub async fn order() {
    let _ = reqwest::get("http://localhost/shop/orders/7").await;
}

pub async fn upsert(client: &reqwest::Client) {
    let _ = client.request(Method::PUT, "/shop/orders").send().await;
}
