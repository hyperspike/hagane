// The portal base path ("" at the root, "/portal" by default). The Go
// server rewrites index.html's <base href="/__CODEBOARD_BASE__/"> to the real
// base path plus "/", so document.baseURI carries it.

const placeholder = '/__CODEBOARD_BASE__'

export function deriveBase(baseURI: string, dev = false): string {
  let path = new URL(baseURI).pathname
  while (path.endsWith('/')) path = path.slice(0, -1)
  // Under `vite dev` nothing rewrites the placeholder; assume the default.
  if (path === placeholder) return dev ? '/portal' : ''
  return path
}

export const base = deriveBase(document.baseURI, import.meta.env.DEV)

/** A URL inside the portal: base + path (path starts with "/"). */
export function portalURL(path: string): string {
  return base + path
}

/** The API URL for a path, with query parameters (empty values dropped). */
export function apiURL(path: string, query: Record<string, string | boolean | undefined> = {}): string {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v === undefined || v === '' || v === false) continue
    q.set(k, String(v))
  }
  const s = q.toString()
  return `${base}/api/v1${path}${s ? '?' + s : ''}`
}

export function loginURL(next: string): string {
  return `${base}/login?next=${encodeURIComponent(next)}`
}
