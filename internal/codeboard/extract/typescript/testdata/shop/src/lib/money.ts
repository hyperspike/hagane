/**
 * Formats cents.
 * @param cents amount
 */
export function format(cents: number): string {
  return (cents / 100).toFixed(2);
}

export const CURRENCY = "USD";

export interface Priced {
  price(): number;
}
