import assert from "node:assert/strict";
import { test } from "node:test";
import { checkPackageTag, kindOf, parseTagRules, patternsIn, pullCommand, shortDigest, tagRulesText } from "./packages.ts";

const digest = "sha256:" + "ab".repeat(32);
const index = "application/vnd.oci.image.index.v1+json";
const manifest = "application/vnd.oci.image.manifest.v1+json";

test("what a version is", () => {
  assert.equal(kindOf({ artifact_type: "", media_type: index }), "Image");
  assert.equal(kindOf({ artifact_type: "application/vnd.oci.image.config.v1+json", media_type: manifest }), "Image");
  assert.equal(kindOf({ artifact_type: "application/vnd.cncf.helm.config.v1+json", media_type: manifest }), "Helm chart");
  assert.equal(kindOf({ artifact_type: "application/x.thing", media_type: manifest }), "application/x.thing");
});

test("how to pull it", () => {
  assert.equal(pullCommand("h/a/b", { artifact_type: "", media_type: index, digest, tags: ["v1", "latest"] }), "docker pull h/a/b:v1");
  assert.equal(pullCommand("h/a/b", { artifact_type: "", media_type: index, digest, tags: [] }), `docker pull h/a/b@${digest}`);
  assert.equal(pullCommand("h/a/b", { artifact_type: "application/vnd.cncf.helm.config.v1+json", media_type: manifest, digest, tags: ["1.0.0"] }), "helm pull oci://h/a/b --version 1.0.0");
  const chart = { artifact_type: "application/vnd.cncf.helm.config.v1+json", media_type: manifest, digest };
  assert.equal(pullCommand("h/a/b", { ...chart, tags: ["stable", "1.0.0_build5"] }), "helm pull oci://h/a/b --version 1.0.0+build5");
  assert.equal(pullCommand("h/a/b", { ...chart, tags: ["stable"] }), `helm pull oci://h/a/b@${digest}`);
});

test("names", () => {
  assert.equal(shortDigest(digest), "abababababab");
  assert.equal(checkPackageTag("v1.2_x-3"), "");
  for (const bad of ["", ".x", "a b", "a/b", "x".repeat(129)]) assert.notEqual(checkPackageTag(bad), "");
  assert.deepEqual(patternsIn("v*, r1\n\nv*  x?"), ["v*", "r1", "x?"]);
});

test("retention's tag rules, as text", () => {
  const { rules, error } = parseTagRules("agent-*  7 3\n\n  pr-* 14 ");
  assert.equal(error, "");
  assert.deepEqual(rules, [{ pattern: "agent-*", older_than_days: 7, keep: 3 }, { pattern: "pr-*", older_than_days: 14, keep: 0 }]);
  assert.equal(tagRulesText(rules), "agent-* 7 3\npr-* 14");
  assert.match(parseTagRules("a(b) 7").error, /Line 1: the pattern/);
  assert.match(parseTagRules("ok 7\nok 0").error, /Line 2: after the pattern/);
  assert.match(parseTagRules("ok 7 -1").error, /newest/);
  assert.match(parseTagRules("ok 7 1 x").error, /newest/);
});
