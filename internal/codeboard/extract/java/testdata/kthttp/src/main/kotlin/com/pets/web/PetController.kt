package com.pets.web

import org.springframework.web.bind.annotation.*

@RestController
@RequestMapping("/api/pets")
class PetController(private val store: PetStore) {
    @GetMapping("/{id}")
    fun get(@PathVariable id: Long): Pet = store.find(id)

    @PostMapping
    fun create(@RequestBody pet: Pet): Pet = store.save(pet)

    @RequestMapping(value = ["/{id}/photo"], method = [RequestMethod.GET, RequestMethod.PUT])
    fun photo(@PathVariable id: Long) {}
}

class PetStore {
    fun find(id: Long): Pet = Pet(id)
    fun save(p: Pet): Pet = p
}

data class Pet(val id: Long)
