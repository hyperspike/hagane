import type { SQSHandler } from 'aws-lambda';
import { onOrder } from '../handlers';

export const handler: SQSHandler = async (event) => {
  onOrder();
};
