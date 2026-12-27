// Durations as time tracking (D10) writes them: w (5 days), d (8 hours),
// h and m, as GitLab counts; a bare number is hours.

const UNIT: Record<string, number> = { mo: 9600, w: 2400, d: 480, h: 60, m: 1 };

export function parseMinutes(s: string): number | null {
  let t = s.trim();
  const neg = t.startsWith("-");
  if (neg) t = t.slice(1).trim();
  if (!t) return null;
  if (/^\d+(\.\d+)?$/.test(t)) t += "h";
  let total = 0;
  for (const p of t.split(/\s+/)) {
    const m = /^(\d+(?:\.\d+)?)(mo|w|d|h|m)$/.exec(p);
    if (!m) return null;
    total += Number(m[1]) * (UNIT[m[2] ?? ""] ?? 0);
  }
  if (total < 1) return null;
  return (neg ? -1 : 1) * Math.round(total);
}

export function formatMinutes(n: number): string {
  if (n === 0) return "0m";
  const sign = n < 0 ? "-" : "";
  let r = Math.abs(n);
  const parts: string[] = [];
  for (const [u, v] of [["w", 2400], ["d", 480], ["h", 60], ["m", 1]] as const) {
    if (r >= v) {
      parts.push(`${Math.floor(r / v)}${u}`);
      r %= v;
    }
  }
  return sign + parts.join(" ");
}
