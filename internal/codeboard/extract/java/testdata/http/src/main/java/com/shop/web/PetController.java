package com.shop.web;

import com.shop.model.Pet;

@RestController
@RequestMapping("/api/pets")
public class PetController {
    @GetMapping("/{id}")
    public Pet get(@PathVariable long id) {
        return null;
    }

    @PostMapping
    public Pet create(@RequestBody Pet pet) {
        return pet;
    }

    @RequestMapping(value = "/{id}/photo", method = {RequestMethod.GET, RequestMethod.PUT})
    public byte[] photo(@PathVariable long id) {
        return null;
    }

    @GetMapping(path = "/files/**")
    public String files() {
        return "";
    }
}
