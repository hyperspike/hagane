package com.shop.api;

import com.shop.model.Pet;

@javax.annotation.Generated(value = "org.openapitools.codegen.languages.SpringCodegen")
@RequestMapping("${openapi.pets.base-path:/v1}")
public interface PetsApi {
    @Operation(operationId = "showPetById", summary = "Info for a specific pet")
    @RequestMapping(method = RequestMethod.GET, value = "/pets/{petId}", produces = {"application/json"})
    default ResponseEntity<Pet> showPetById(@PathVariable("petId") String petId) {
        return null;
    }
}
