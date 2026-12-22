// Imports aws-lambda, but none of these is a handler.
import type { SQSEvent } from 'aws-lambda';

declare function wrap(f: unknown): unknown;
const base = async () => {};

export function parse(event: SQSEvent) {}
export const handler = (x: string) => x;
export const notMiddy = wrap(base);
