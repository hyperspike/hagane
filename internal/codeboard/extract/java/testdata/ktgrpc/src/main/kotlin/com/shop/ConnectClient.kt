package com.shop

import com.connectrpc.ProtocolClient
import shop.v1.PetServiceClient

class Pets(client: ProtocolClient) {
    private val pets = PetServiceClient(client)
    suspend fun one() = pets.getPet(GetPetRequest())
}
