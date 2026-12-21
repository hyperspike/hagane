import { test } from "node:test";
import assert from "node:assert/strict";
import { below, teamTree } from "./teams.ts";
import type { Team } from "@/api/types";

const t = (slug: string, parent?: string) => ({ slug, name: slug, parent: parent ?? null }) as Team;
const teams = [t("web", "eng"), t("eng"), t("ops"), t("api", "eng"), t("edge", "web"), t("lost", "gone")];

test("tree: parents first, children by name, orphans at the top", () => {
  assert.deepEqual(teamTree(teams).map((x) => `${x.depth}:${x.team.slug}`), ["0:eng", "1:api", "1:web", "2:edge", "0:lost", "0:ops"]);
});
test("below: itself and its descendants", () => {
  assert.deepEqual([...below(teams, "eng")].sort(), ["api", "edge", "eng", "web"]);
  assert.deepEqual([...below(teams, "ops")], ["ops"]);
});
