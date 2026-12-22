package com.shop;

public final class PetServiceGrpc {
    public static final java.lang.String SERVICE_NAME = "shop.v1.PetService";

    public static MethodDescriptor<Pet, Pet> getGetPetMethod() {
        return MethodDescriptor.newBuilder()
            .setFullMethodName(generateFullMethodName(SERVICE_NAME, "GetPet"))
            .build();
    }
}
