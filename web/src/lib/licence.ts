// The cell's licence, for enterprise owners (docs/design/shipping.md, §3).
import type { components } from "@/api/schema";

export type Licence = components["schemas"]["Licence"];

/** Whether the banner shows: anything but a valid licence, unless the
 * cell doesn't enforce licences (off), when nothing is limited. */
export const needsAttention = (l: Licence | null | undefined): boolean =>
  !!l && l.state !== "off" && (l.state !== "valid" || l.tampered);

/** "12 of 50 seats used", or "12 people; no seat limit" in a trial. */
export function seatsText(l: Licence): string {
  if (!l.seats) return `${l.seats_used} ${l.seats_used === 1 ? "person" : "people"}; no seat limit`;
  return `${l.seats_used} of ${l.seats} seats used`;
}

/** Days from now until at, rounded up; 0 once it's past. */
export function daysLeft(at: string | undefined, now = Date.now()): number {
  if (!at) return 0;
  return Math.max(0, Math.ceil((Date.parse(at) - now) / 86400000));
}

export const STATE_LABEL: Record<Licence["state"], string> = {
  off: "Not enforced",
  trial: "Trial",
  valid: "Licensed",
  expiring: "Expiring",
  grace: "Expired, in its grace period",
  expired: "Expired: read-only",
};
