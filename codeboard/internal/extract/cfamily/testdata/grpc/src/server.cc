#include "pets.grpc.pb.h"

class PetServiceImpl final : public shop::v1::PetService::Service {
 public:
  grpc::Status GetPet(grpc::ServerContext* ctx, const Pet* req, Pet* reply) override;
  grpc::Status ListPets(grpc::ServerContext* ctx, const Pet* req, grpc::ServerWriter<Pet>* w) override {
    return grpc::Status::OK;
  }
};

grpc::Status PetServiceImpl::GetPet(grpc::ServerContext* ctx, const Pet* req, Pet* reply) {
  return grpc::Status::OK;
}
