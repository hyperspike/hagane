package com.shop.fake;

import com.acme.cli.Command;
import com.acme.kafka.KafkaListener;

// Same-named annotations from other packages are not entry points.
@Command(name = "fake")
public class Lookalikes implements Runnable {
    @Scheduled(cron = "0 0 * * *")
    void local() {}

    @KafkaListener(topics = "nope")
    void listen(String m) {}

    public void run() {}
}
