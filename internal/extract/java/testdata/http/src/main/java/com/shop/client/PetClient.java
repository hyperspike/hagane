package com.shop.client;

import com.shop.model.Pet;

@FeignClient(name = "pets", path = "/api/pets")
public interface PetClient {
    @GetMapping("/{id}")
    Pet get(@PathVariable("id") long id);
}
