use utoipa::ToSchema;

#[utoipa::path(get, path = "/pets/{id}", operation_id = "getPet")]
pub async fn get_pet() {}

#[utoipa::path(delete, path = "/pets/{id}")]
pub async fn delete_pet() {}

pub async fn create_pet() {}

pub async fn health() {}

/// A pet.
#[derive(Serialize, ToSchema)]
pub struct Pet {
    id: u64,
}
