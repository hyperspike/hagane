package com.pets.msg

import com.pets.common.Crons
import com.pets.common.PREFIX
import org.springframework.kafka.annotation.KafkaListener
import org.springframework.scheduling.annotation.Scheduled

class ConstListener {
    companion object {
        const val AUDIT = "$PREFIX.audit"
    }

    @KafkaListener(topics = [Topics.ORDERS, AUDIT, "\${app.topic}"])
    fun onOrder(m: String) {}

    @KafkaListener(topics = [PREFIX + ".refunds", Topics.NOT_CONST])
    fun onRefund(m: String) {}

    @Scheduled(cron = Crons.HOURLY)
    fun hourly() {}
}
