package com.pets.client

import io.ktor.client.*
import retrofit2.http.GET
import retrofit2.http.Path

interface PetApi {
    @GET("api/pets/{id}")
    fun pet(@Path("id") id: Long): Any
}

class OrderClient(private val client: HttpClient, private val baseUrl: String) {
    suspend fun order(id: String) = client.get("$baseUrl/v1/orders/$id")
    suspend fun place() = client.request("/v1/orders") { method = HttpMethod.Post }
    suspend fun health() = client.get("http://pets.local/health")
    fun notAUrl(m: Map<String, String>) = m.get("key")
}
