mod client;

pub mod pets {
    tonic::include_proto!("shop.v1");
}

use pets::pet_service_server::{PetService, PetServiceServer};

#[derive(Default)]
pub struct Pets {}

#[tonic::async_trait]
impl PetService for Pets {
    async fn get_pet(&self, request: Request<Pet>) -> Result<Response<Pet>, Status> {
        Ok(Response::new(request.into_inner()))
    }

    async fn list_pets(&self, request: Request<Pet>) -> Result<Response<Self::ListPetsStream>, Status> {
        todo!()
    }
}

fn main() {}
