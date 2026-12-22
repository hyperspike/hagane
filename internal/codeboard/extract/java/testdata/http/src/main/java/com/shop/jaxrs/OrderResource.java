package com.shop.jaxrs;

@Path("/orders")
public class OrderResource {
    @GET
    @Path("{id: [0-9]+}")
    public String get(@PathParam("id") long id) {
        return "";
    }

    @POST
    public void create(String body) {}
}
