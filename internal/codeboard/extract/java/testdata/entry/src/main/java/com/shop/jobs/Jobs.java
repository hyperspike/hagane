package com.shop.jobs;

import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;

@Component
public class Jobs {
    @Scheduled(cron = "0 3 * * *")
    public void nightly() {
        cleanup();
    }

    @Scheduled(fixedRate = 5000)
    public void poll() {}

    @Scheduled(fixedDelayString = "${poll.delay:PT1M}")
    public void slow() {}

    void cleanup() {}
}
