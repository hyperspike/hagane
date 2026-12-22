// A role's permissions, grouped for choosing: repo.issues.write is in
// "issues". What a level offers is everything its built-in roles hold.
import type { components } from "@/api/schema";

type Role = components["schemas"]["Role"];

/** Every permission held by a role at the level, sorted. */
export function offered(roles: Role[], level: "repo" | "org"): string[] {
  const all = new Set<string>();
  for (const r of roles) if (r.level === level) for (const p of r.permissions) if (p.startsWith(`${level}.`)) all.add(p);
  return [...all].sort();
}

/** [["issues", ["repo.issues.read", "repo.issues.write"]], ...], in order. */
export function grouped(perms: string[]): [string, string[]][] {
  const g = new Map<string, string[]>();
  for (const p of perms) {
    const parts = p.split(".");
    const k = parts.length > 2 ? parts[1]! : "general";
    g.set(k, [...(g.get(k) ?? []), p]);
  }
  return [...g.entries()];
}

/** repo.issues.write → "issues: write"; repo.fork → "fork". */
export const permWords = (p: string) => {
  const parts = p.split(".").slice(1);
  return parts.length > 1 ? `${parts.slice(0, -1).join(".")}: ${parts[parts.length - 1]}` : parts[0] ?? p;
};
