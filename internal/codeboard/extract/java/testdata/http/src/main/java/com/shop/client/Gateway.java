package com.shop.client;

import com.shop.model.Pet;

public class Gateway {
    private RestTemplate restTemplate;
    private WebClient webClient;
    private String baseUrl;

    public Pet pet(long id) {
        return restTemplate.getForObject(baseUrl + "/api/pets/{id}", Pet.class, id);
    }

    public void order() {
        webClient.post().uri("/orders").retrieve();
    }

    public void remove(long id) {
        restTemplate.exchange("/api/pets/" + id, HttpMethod.DELETE, null, Void.class);
    }
}
