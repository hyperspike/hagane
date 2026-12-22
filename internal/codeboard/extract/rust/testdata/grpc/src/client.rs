use crate::pets::pet_service_client::PetServiceClient;

pub async fn fetch() -> Result<(), Box<dyn std::error::Error>> {
    let mut client = PetServiceClient::connect("http://[::1]:50051").await?;
    let _ = client.get_pet(Pet::default()).await?;
    Ok(())
}

pub struct Watcher {
    client: PetServiceClient<Channel>,
}

impl Watcher {
    pub async fn watch(&mut self) {
        let _ = self.client.list_pets(Pet::default()).await;
    }
}
