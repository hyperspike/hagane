package com.shop.jobs;

import io.micronaut.scheduling.annotation.*;

public class MnJobs {
    @Scheduled(fixedRate = "5m")
    void refresh() {}
}
