import { test } from "node:test";
import assert from "node:assert/strict";
import { stepUpTarget, stepUpURL } from "./stepup.ts";

test("stepUpTarget takes only this host's step-up paths", () => {
  assert.equal(stepUpTarget({ code: "step_up_required", sign_in: "/login/acme-okta/step-up" }), "/login/acme-okta/step-up");
  assert.equal(stepUpTarget({ code: "sso_required", sign_in: "/login/acme-okta" }), undefined);
  assert.equal(stepUpTarget({ code: "step_up_required" }), undefined);
  assert.equal(stepUpTarget({ code: "step_up_required", sign_in: "https://evil.example/login/x/step-up" }), undefined);
  assert.equal(stepUpTarget({ code: "step_up_required", sign_in: "//evil.example/step-up" }), undefined);
  assert.equal(stepUpTarget(undefined), undefined);
});

test("stepUpURL comes back to where the person was, on this site only", () => {
  assert.equal(stepUpURL("/login/acme/step-up", "/acme/widgets/settings?tab=danger"),
    "/login/acme/step-up?return_to=%2Facme%2Fwidgets%2Fsettings%3Ftab%3Ddanger");
  assert.equal(stepUpURL("/login/acme/step-up", "//evil.example"), "/login/acme/step-up?return_to=%2F");
});
