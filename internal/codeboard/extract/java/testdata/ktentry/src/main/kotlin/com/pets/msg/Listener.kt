package com.pets.msg

import org.springframework.kafka.annotation.KafkaListener
import org.springframework.kafka.annotation.KafkaListener as Listen

class Listener {
    @KafkaListener(topics = ["orders", "refunds"])
    fun onOrder(m: String) {}

    @Listen(topics = arrayOf("audit"))
    fun onAudit(m: String) {}
}
