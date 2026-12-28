import assert from "node:assert/strict";
import { test } from "node:test";
import { cosignCommand, keyURL, predicateLabel } from "./attestations.ts";

test("predicate types read as names", () => {
  assert.equal(predicateLabel("https://slsa.dev/provenance/v1"), "SLSA provenance");
  assert.equal(predicateLabel("https://example.com/mine"), "https://example.com/mine");
});

test("the cosign command", () => {
  assert.equal(
    cosignCommand("h.example/acme/widgets", "sha256:ab", "https://slsa.dev/provenance/v1", "https://h.example/.well-known/hagane/attestation.pub"),
    "cosign verify-attestation --key https://h.example/.well-known/hagane/attestation.pub --type slsaprovenance1 --rekor-threshold=0 --timestamp-threshold=0 h.example/acme/widgets@sha256:ab",
  );
  assert.equal(cosignCommand("i", "d", "https://spdx.dev/Document", "k").includes("--type https://spdx.dev/Document"), true);
});

test("a retired key's URL", () => {
  const u = "https://h.example/.well-known/hagane/attestation.pub";
  assert.equal(keyURL(u, "abc", true), u);
  assert.equal(keyURL(u, "abc", false), "https://h.example/.well-known/hagane/attestation-keys/abc.pub");
});
