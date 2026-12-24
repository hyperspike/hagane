// Newline-delimited JSON, as a stream's chunks arrive: whole lines parsed,
// the part after the last newline kept for the next chunk.

export interface Split<T> {
  items: T[];
  rest: string;
}

export function splitLines<T>(rest: string, chunk: string): Split<T> {
  const text = rest + chunk;
  const parts = text.split("\n");
  const tail = parts.pop() ?? "";
  return { items: parts.filter((p) => p.trim() !== "").map((p) => JSON.parse(p) as T), rest: tail };
}

/** Each object of an NDJSON body, until it ends (or its fetch is aborted). */
export async function* readLines<T>(body: ReadableStream<Uint8Array>): AsyncGenerator<T> {
  const reader = body.getReader();
  const dec = new TextDecoder();
  let rest = "";
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      const s = splitLines<T>(rest, dec.decode(value, { stream: true }));
      rest = s.rest;
      yield* s.items;
    }
    rest += dec.decode();
    if (rest.trim() !== "") yield JSON.parse(rest) as T;
  } finally {
    reader.releaseLock();
  }
}
