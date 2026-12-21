/**
 * A return_to the server will honour: a path on this site, never
 * "//host" or "/\host" (which browsers treat as another origin).
 */
export function safeReturnTo(v: unknown): string {
  if (typeof v !== "string" || !v.startsWith("/") || v.startsWith("//") || v.startsWith("/\\") || /[\r\n]/.test(v)) return "/";
  return v;
}
