package com.pets.fake

import com.acme.Scheduled
import com.acme.Command

@Command(name = "fake")
class Fake : Runnable {
    @Scheduled(cron = "0 0 * * *")
    fun tick() {}

    override fun run() {}
}
