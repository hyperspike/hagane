package com.pets.fake

import com.acme.Scheduled
import com.acme.Command

@Command(name = "fake")
class Fake : Runnable {
    @Scheduled(cron = "0 0 * * *")
    fun tick() {}

    override fun run() {}
}

// A RequestHandler from elsewhere.
class FakeHandler : com.acme.RequestHandler<String, String> {
    fun handleRequest(s: String, c: Any): String = s
}
