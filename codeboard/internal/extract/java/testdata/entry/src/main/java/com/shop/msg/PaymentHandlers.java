package com.shop.msg;

import org.springframework.kafka.annotation.KafkaHandler;
import org.springframework.kafka.annotation.KafkaListener;

@KafkaListener(topics = "payments")
public class PaymentHandlers {
    @KafkaHandler
    public void card(String c) {}
}
