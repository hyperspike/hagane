import { Injectable } from '@nestjs/common';
import { Cron, Interval } from '@nestjs/schedule';
import { EventPattern } from '@nestjs/microservices';
import { NIGHTLY, POLL_MS, Topics } from './topics';

@Injectable()
export class Jobs {
  @Cron(NIGHTLY)
  nightly() {}

  @Interval(POLL_MS)
  poll() {}

  @EventPattern(Topics.Payments)
  paid() {}
}
