#include "pets.grpc.pb.h"

class PetClient {
 public:
  explicit PetClient(std::shared_ptr<grpc::Channel> channel) : stub_(shop::v1::PetService::NewStub(channel)) {}

  void Get() {
    grpc::ClientContext ctx;
    Pet req, reply;
    stub_->GetPet(&ctx, req, &reply);
    stub_->async()->ListPets(&ctx, &req, nullptr);
  }

 private:
  std::unique_ptr<shop::v1::PetService::Stub> stub_;
};

void OneShot(std::shared_ptr<grpc::Channel> ch) {
  auto stub = shop::v1::PetService::NewStub(ch);
  grpc::ClientContext ctx;
  Pet req, reply;
  stub->PrepareAsyncGetPet(&ctx, req, nullptr);
}
