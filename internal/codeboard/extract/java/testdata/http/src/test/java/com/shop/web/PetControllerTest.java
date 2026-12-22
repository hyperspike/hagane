package com.shop.web;

class PetControllerTest {
    private MockMvc mockMvc;

    void getsAPet() throws Exception {
        mockMvc.perform(get("/api/pets/1")).andExpect(status().isOk());
    }
}
