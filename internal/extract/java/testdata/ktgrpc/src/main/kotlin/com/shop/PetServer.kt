package com.shop

import shop.v1.PetServiceGrpcKt

class PetServer : PetServiceGrpcKt.PetServiceCoroutineImplBase() {
    override suspend fun getPet(request: GetPetRequest): Pet = Pet()
    override fun listPets(request: ListPetsRequest) = flow { }
}

class PetClient(private val stub: PetServiceGrpcKt.PetServiceCoroutineStub) {
    suspend fun get() = stub.withDeadlineAfter(1, SECONDS).getPet(GetPetRequest())
    fun blocking(channel: Channel) {
        val b = PetServiceGrpc.newBlockingStub(channel)
        b.listPets(ListPetsRequest())
    }
}
