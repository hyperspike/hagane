package com.shop.msg;

import io.micronaut.configuration.kafka.annotation.KafkaClient;
import io.micronaut.configuration.kafka.annotation.KafkaListener;
import io.micronaut.configuration.kafka.annotation.Topic;

@KafkaListener(groupId = "stock")
class StockListener {
    @Topic("stock")
    void onStock(String s) {}
}

@KafkaClient
interface StockClient {
    @Topic("stock")
    void send(String s);
}
