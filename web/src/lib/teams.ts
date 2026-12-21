// Teams nest: a team's members hold the repo roles of every team above it.
import type { Team } from "@/api/types";

/** Teams in tree order (each after its parent), with their depth. */
export function teamTree(teams: readonly Team[]): { team: Team; depth: number }[] {
  const bySlug = new Map(teams.map((t) => [t.slug, t]));
  const kids = new Map<string, Team[]>();
  const roots: Team[] = [];
  for (const t of teams) {
    if (t.parent && bySlug.has(t.parent)) {
      if (!kids.has(t.parent)) kids.set(t.parent, []);
      kids.get(t.parent)!.push(t);
    } else roots.push(t);
  }
  const byName = (a: Team, b: Team) => a.name.localeCompare(b.name);
  const out: { team: Team; depth: number }[] = [];
  const seen = new Set<string>();
  const walk = (t: Team, depth: number) => {
    if (seen.has(t.slug)) return;
    seen.add(t.slug);
    out.push({ team: t, depth });
    for (const k of (kids.get(t.slug) ?? []).sort(byName)) walk(k, depth + 1);
  };
  for (const r of roots.sort(byName)) walk(r, 0);
  return out;
}

/** The slugs a team may not be put under: itself and every team below it. */
export function below(teams: readonly Team[], slug: string): Set<string> {
  const out = new Set([slug]);
  let grew = true;
  while (grew) {
    grew = false;
    for (const t of teams) if (t.parent && out.has(t.parent) && !out.has(t.slug)) (out.add(t.slug), (grew = true));
  }
  return out;
}
