import { test } from "node:test";
import assert from "node:assert/strict";
import { headLabel, headRepo } from "./pulls.ts";
import type { Pull } from "@/api/types";

const pull = (head: Partial<Pull["head"]>) => ({ head: { ref: "fix", sha: "", ...head } }) as Pull;
const base = { owner: "acme", repo: "widgets" };

test("head: same repo", () => {
  assert.equal(headLabel(pull({})), "fix");
  assert.deepEqual(headRepo(pull({}), base), base);
});
test("head: a fork, and a fork that is gone", () => {
  assert.equal(headLabel(pull({ cross_repo: true, repo: "bob/widgets" })), "bob:fix");
  assert.deepEqual(headRepo(pull({ cross_repo: true, repo: "bob/widgets" }), base), { owner: "bob", repo: "widgets" });
  assert.equal(headRepo(pull({ cross_repo: true, repo: "" }), base), undefined);
});
