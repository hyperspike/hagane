import { test } from "node:test";
import assert from "node:assert/strict";
import { readLines, splitLines } from "./ndjson.ts";

test("splitLines keeps a partial line for the next chunk", () => {
  const a = splitLines<{ n: number }>("", '{"n":1}\n{"n"');
  assert.deepEqual(a.items, [{ n: 1 }]);
  const b = splitLines<{ n: number }>(a.rest, ':2}\n\n');
  assert.deepEqual(b.items, [{ n: 2 }]);
  assert.equal(b.rest, "");
});

test("readLines across chunks, and a last line with no newline", async () => {
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      for (const s of ['{"a":', '1}\n{"a":2}', "\n", '{"a":3}']) c.enqueue(enc.encode(s));
      c.close();
    },
  });
  const got: unknown[] = [];
  for await (const x of readLines(body)) got.push(x);
  assert.deepEqual(got, [{ a: 1 }, { a: 2 }, { a: 3 }]);
});
