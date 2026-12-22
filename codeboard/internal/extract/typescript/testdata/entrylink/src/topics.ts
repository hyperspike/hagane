export const ORDERS = 'orders';
export const PREFIX = 'shop';
export const Topics = { Payments: 'payments', Nested: { Deep: 'deep' } } as const;
export enum Queue {
  Emails = 'emails',
  Reports = 'reports',
}
export const EVENTS = `${PREFIX}.events`;
export const NIGHTLY = '0 3 * * *';
export const POLL_MS = 10000;
