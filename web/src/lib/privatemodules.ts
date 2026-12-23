// An org's private packages are stored as GOPRIVATE lists them, comma
// separated; the settings page edits them one a line.

/** The patterns in a stored list, without empty entries or spaces. */
export function splitPatterns(list: string): string[] {
  return list
    .split(",")
    .map((p) => p.trim())
    .filter(Boolean);
}

/** The stored list for patterns typed one a line (or comma separated). */
export function joinPatterns(text: string): string {
  return [...new Set(text.split(/[\n,]/).map((p) => p.trim()).filter(Boolean))].join(",");
}
