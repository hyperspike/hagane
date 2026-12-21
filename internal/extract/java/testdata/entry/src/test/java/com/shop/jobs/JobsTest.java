package com.shop.jobs;

import org.springframework.scheduling.annotation.Scheduled;

public class JobsTest {
    @Scheduled(cron = "* * * * *")
    void tick() {}
}
