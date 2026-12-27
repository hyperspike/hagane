// Maintenance mode as the SPA shows it (docs/design/maintenance-and-upgrades.md):
// every API answer carries Hagane-Maintenance while the mode isn't off, and
// then GET /meta says why and until when. Pure: the banner keeps the state.

export interface Maintenance {
  mode: "off" | "draining" | "read-only";
  source?: string;
  reason?: string;
  started_at?: string;
  drain_until?: string;
  until?: string;
}

/** The header's mode, or "off" when it's absent or unknown. */
export function headerMode(value: string | null): Maintenance["mode"] {
  return value === "draining" || value === "read-only" ? value : "off";
}

function at(iso: string): string {
  return new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

/** What the banner says: a sentence or two, or "" when off. */
export function bannerText(m: Maintenance, now: Date = new Date()): string {
  if (m.mode === "off") return "";
  const parts: string[] = [];
  if (m.source === "licence") {
    parts.push(m.reason || "Hagane's licence has expired.");
  } else {
    parts.push(m.mode === "draining" ? "Hagane is about to go into maintenance." : "Hagane is in maintenance.");
    if (m.reason) parts.push(m.reason.endsWith(".") ? m.reason : `${m.reason}.`);
  }
  parts.push("Changes are paused; reading, cloning and pulling go on.");
  if (m.until && new Date(m.until) > now) parts.push(`Expected back by ${at(m.until)}.`);
  return parts.join(" ");
}

/** Whether writes are refused: composers and forms wait. */
export function refusesWrites(m: Maintenance): boolean {
  return m.mode !== "off";
}
