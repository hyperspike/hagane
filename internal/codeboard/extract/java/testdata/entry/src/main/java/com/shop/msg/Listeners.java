package com.shop.msg;

import org.springframework.amqp.rabbit.annotation.RabbitListener;
import org.springframework.cloud.stream.annotation.StreamListener;
import org.springframework.cloud.stream.messaging.Sink;
import org.springframework.jms.annotation.JmsListener;
import org.springframework.kafka.annotation.KafkaListener;
import io.awspring.cloud.sqs.annotation.SqsListener;
import org.eclipse.microprofile.reactive.messaging.Incoming;

public class Listeners {
    @KafkaListener(topics = {"orders", "refunds"}, groupId = "shop")
    public void onOrder(String m) {}

    @RabbitListener(queues = "mail")
    public void onMail(String m) {}

    @JmsListener(destination = "audit")
    public void onAudit(String m) {}

    @SqsListener("events")
    public void onEvent(String m) {}

    @StreamListener(Sink.INPUT)
    public void onStream(String m) {}

    @Incoming("prices")
    public void onPrice(double p) {}
}
