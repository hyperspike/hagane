import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { SCOPE_GROUPS } from "./scopes.ts";

test("every scope offered is one the API defines", () => {
  const spec = readFileSync(new URL("../../../dist/openapi.yaml", import.meta.url), "utf8");
  for (const g of SCOPE_GROUPS) for (const s of g.scopes) assert.match(spec, new RegExp(`^\\s+${s.scope}: `, "m"), s.scope);
});
