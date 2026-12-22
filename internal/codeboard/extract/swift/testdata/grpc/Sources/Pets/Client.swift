import GRPC

func fetch(channel: GRPCChannel) async throws {
    let client = Shop_V1_PetServiceAsyncClient(channel: channel)
    _ = try await client.getPet(Shop_V1_Pet())
}

final class Watcher {
    private let pets: Shop_V1_PetServiceClientInterface

    init(pets: Shop_V1_PetServiceClientInterface) {
        self.pets = pets
    }

    func watch() async {
        _ = await self.pets.listPets(request: Shop_V1_Pet())
    }
}
