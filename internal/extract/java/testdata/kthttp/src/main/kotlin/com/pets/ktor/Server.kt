package com.pets.ktor

import io.ktor.server.application.*
import io.ktor.server.routing.*

fun Application.module() {
    routing {
        get("/health") { call.respondText("ok") }
        route("/v1/orders") {
            get { listOrders() }
            get("/{id}") { loadOrder(call.parameters["id"]) }
            post { placeOrder() }
        }
        stockRoutes()
    }
}

fun Route.stockRoutes() {
    get("/stock/{sku}") { countStock() }
}

fun listOrders() {}
fun loadOrder(id: String?) {}
fun placeOrder() {}
fun countStock() {}
