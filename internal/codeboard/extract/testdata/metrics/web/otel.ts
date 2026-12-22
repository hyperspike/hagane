import { metrics } from '@opentelemetry/api';

const meter = metrics.getMeter('web');

export const clicks = meter.createCounter('web.clicks', { unit: '1' });
