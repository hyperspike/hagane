import { test } from "node:test";
import assert from "node:assert/strict";
import { createBody, cweIds, formOf, updateBody } from "./advisories.ts";

test("cweIds reads numbers and ids, once each", () => {
  assert.deepEqual(cweIds("79, cwe-22 79  CWE-22"), ["CWE-79", "CWE-22"]);
  assert.deepEqual(cweIds(""), []);
});

test("updateBody leaves the severity to the vector, and drops packages with no name", () => {
  const f = formOf();
  f.summary = " XSS ";
  f.severity = "high";
  f.vector = "CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N";
  f.packages = [
    { ecosystem: "npm", name: "left-pad", range: ">= 1.0.0, < 1.2.0", patched: "1.2.0" },
    { ecosystem: "go", name: " ", range: "", patched: "" },
  ];
  const b = updateBody(f);
  assert.equal(b.summary, "XSS");
  assert.equal(b.severity, "");
  assert.deepEqual(b.vulnerabilities, [{ package: { ecosystem: "npm", name: "left-pad" }, vulnerable_version_range: ">= 1.0.0, < 1.2.0", patched_versions: "1.2.0" }]);
});

test("createBody leaves out what is empty", () => {
  const f = formOf();
  f.summary = "x";
  f.severity = "low";
  assert.deepEqual(createBody(f), { summary: "x", description: "", cwe_ids: [], vulnerabilities: [], severity: "low" });
});
