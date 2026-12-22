import { Injectable } from '@nestjs/common';
import { Cron, CronExpression, Interval, Timeout } from '@nestjs/schedule';
import { Controller } from '@nestjs/common';
import { EventPattern, MessagePattern } from '@nestjs/microservices';
import { Process, Processor } from '@nestjs/bull';

@Injectable()
export class Tasks {
  @Cron('45 * * * * *')
  everyMinute() {}

  @Cron(CronExpression.EVERY_HOUR)
  hourly() {}

  @Interval('poll', 10000)
  poll() {}

  @Timeout(5000)
  once() {}

  // Not an entry point.
  helper() {}
}

@Controller()
export class Orders {
  @MessagePattern({ cmd: 'sum' })
  sum(data: number[]) {}

  @EventPattern('order_created')
  created(data: unknown) {}
}

@Processor('audio')
export class AudioConsumer {
  @Process('transcode')
  transcode(job: unknown) {}

  @Process()
  any(job: unknown) {}
}
