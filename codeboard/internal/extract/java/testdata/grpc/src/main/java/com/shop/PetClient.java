package com.shop;

public class PetClient {
    private final PetServiceGrpc.PetServiceBlockingStub blockingStub;

    public PetClient(Channel channel) {
        blockingStub = PetServiceGrpc.newBlockingStub(channel);
    }

    public Pet get(Pet req) {
        return blockingStub.withDeadlineAfter(5, TimeUnit.SECONDS).getPet(req);
    }

    public void stream(Channel channel) {
        var async = PetServiceGrpc.newStub(channel);
        async.listPets(null, null);
    }
}
