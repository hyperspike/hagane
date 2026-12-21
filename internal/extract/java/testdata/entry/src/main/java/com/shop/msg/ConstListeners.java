package com.shop.msg;

import static com.shop.common.Names.QUEUE;

import com.acme.External;
import com.shop.common.Crons;
import com.shop.common.Names;
import org.springframework.amqp.rabbit.annotation.RabbitListener;
import org.springframework.cloud.stream.annotation.StreamListener;
import org.springframework.cloud.stream.messaging.Processor;
import org.springframework.jms.annotation.JmsListener;
import org.springframework.kafka.annotation.KafkaListener;
import org.springframework.scheduling.annotation.Scheduled;

// Constants in annotation arguments resolve across classes and files.
public class ConstListeners {
    static final String LOCAL = "local";

    @KafkaListener(topics = {Topics.ORDERS, LOCAL, "${app.topic}"})
    public void onOrder(String m) {}

    @RabbitListener(queues = QUEUE)
    public void onMail(String m) {}

    @JmsListener(destination = Names.ENV + "." + Topics.PAYMENTS)
    public void onAudit(String m) {}

    @StreamListener(Processor.INPUT)
    public void onStream(String m) {}

    @KafkaListener(topics = External.TOPIC)
    public void onExternal(String m) {}

    @KafkaListener(topics = Topics.MUTABLE)
    public void onMutable(String m) {}

    @Scheduled(cron = Crons.NIGHTLY)
    public void nightly() {}

    @Scheduled(fixedRate = Crons.FIVE_MIN)
    public void sweep() {}
}

class Inherits implements Names {
    @RabbitListener(queues = ENV)
    void onEnv(String m) {}
}
