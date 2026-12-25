// Emergency overrides (docs/design/emergency-override.md): who bypasses a
// repo's rulesets for a while, and why.
import { ref } from "vue";
import type { components } from "@/api/schema";

export type Override = components["schemas"]["EmergencyOverride"];

/** Bumped when an override starts or ends here, for what shows them to load again. */
export const overridesChanged = ref(0);

/** The lengths offered, in minutes. */
export const LENGTHS = [15, 30, 60, 120, 240];

export const MIN_REASON = 20;

/** "25 minutes left", "1 hour 5 minutes left"; "ended" once it has. */
export function timeLeft(endsAt: string, now: number = Date.now()): string {
  const m = Math.ceil((Date.parse(endsAt) - now) / 60000);
  if (m <= 0) return "ended";
  const h = Math.floor(m / 60);
  const parts = [h ? `${h} hour${h === 1 ? "" : "s"}` : "", m % 60 ? `${m % 60} minute${m % 60 === 1 ? "" : "s"}` : ""].filter(Boolean);
  return `${parts.join(" ")} left`;
}

/** A length as words: "15 minutes", "1 hour", "4 hours". */
export function lengthWords(minutes: number): string {
  return minutes % 60 === 0 ? `${minutes / 60} hour${minutes === 60 ? "" : "s"}` : `${minutes} minutes`;
}
