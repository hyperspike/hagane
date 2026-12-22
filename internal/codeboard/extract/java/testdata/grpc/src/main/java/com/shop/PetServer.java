package com.shop;

public class PetServer extends PetServiceGrpc.PetServiceImplBase {
    @Override
    public void getPet(Pet request, StreamObserver<Pet> responseObserver) {}

    @Override
    public void listPets(Pet request, StreamObserver<Pet> responseObserver) {}
}
