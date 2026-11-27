import GRPC

final class PetProvider: Shop_V1_PetServiceAsyncProvider {
    func getPet(request: Shop_V1_Pet, context: GRPCAsyncServerCallContext) async throws -> Shop_V1_Pet {
        request
    }
}

struct PetsV2 {}

extension PetsV2: Shop_V1_PetService.SimpleServiceProtocol {
    func listPets(request: Shop_V1_Pet, response: RPCWriter<Shop_V1_Pet>, context: ServerContext) async throws {}
}
