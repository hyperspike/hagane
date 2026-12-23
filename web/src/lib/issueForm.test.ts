import assert from "node:assert/strict";
import { test } from "node:test";
import { compose, missing, start, type Field } from "./issueForm.ts";

const fields: Field[] = [
  { type: "markdown", value: "Thanks" },
  { type: "input", label: "Version", required: true },
  { type: "textarea", label: "Logs", render: "sh" },
  { type: "dropdown", label: "Where", options: [{ label: "here", required: false }, { label: "there", required: false }], default: "there" },
  { type: "checkboxes", label: "Terms", options: [{ label: "I looked", required: true }, { label: "I can help", required: false }] },
];

test("start: what each field begins with", () => {
  assert.deepEqual(fields.map(start), ["Thanks", "", "", "there", []]);
});

test("missing: the first required answer that isn't there", () => {
  assert.equal(missing(fields, ["", " ", "", "", []]), "Version");
  assert.equal(missing(fields, ["", "1", "", "", ["I can help"]]), "I looked");
  assert.equal(missing(fields, ["", "1", "", "", ["I looked"]]), undefined);
});

test("compose: a heading per question", () => {
  assert.equal(
    compose(fields, ["", "1.0", "a\n```\nb\n", "", ["I looked"]]),
    "### Version\n\n1.0\n\n### Logs\n\n````sh\na\n```\nb\n````\n\n### Where\n\n_No response_\n\n### Terms\n\n- [x] I looked\n- [ ] I can help",
  );
});
