import middy from '@middy/core';
import type { SQSEvent } from 'aws-lambda';
import { onOrder } from '../handlers';

export const handler = middy().handler(async (event: SQSEvent) => {
  onOrder();
});
