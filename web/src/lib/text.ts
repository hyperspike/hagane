// File contents as lines for the code views.

/** The lines of a UTF-8 file, without the empty one after a final newline. */
export function linesOf(content: string): string[] {
  if (content === "") return [];
  const lines = content.split(/\r?\n/);
  if (lines[lines.length - 1] === "") lines.pop();
  return lines;
}

/** A commit message without its first paragraph (the subject), which the API's body includes. */
export function messageRest(body: string | undefined): string {
  if (!body) return "";
  const i = body.search(/\r?\n\s*\r?\n/);
  return i < 0 ? "" : body.slice(i).replace(/^\s+/, "").trimEnd();
}
