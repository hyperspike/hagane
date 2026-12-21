package com.pets.jobs

import org.springframework.scheduling.annotation.Scheduled

class Jobs {
    @Scheduled(cron = "0 0 * * *")
    fun nightly() {
        sweep()
    }

    @Scheduled(fixedRate = 5000)
    fun poll() {}

    fun sweep() {}
}
