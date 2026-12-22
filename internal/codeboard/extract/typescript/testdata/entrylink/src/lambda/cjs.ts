import type { ScheduledEvent } from 'aws-lambda';
import { onOrder } from '../handlers';

exports.handler = async (event: ScheduledEvent) => {
  onOrder();
};
