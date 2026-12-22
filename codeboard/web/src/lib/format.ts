// Formatting shared with the server-rendered portal (internal/portal/pages.go).

export function ago(iso: string | undefined, now: Date = new Date()): string {
  if (!iso) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return iso
  const d = (now.getTime() - t.getTime()) / 1000
  if (d < 60) return 'just now'
  if (d < 3600) return `${Math.floor(d / 60)} min ago`
  if (d < 48 * 3600) return `${Math.floor(d / 3600)} h ago`
  if (d < 90 * 86400) return `${Math.floor(d / 86400)} days ago`
  return t.toISOString().slice(0, 10)
}

export function ts(iso: string | undefined): string {
  if (!iso) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return iso
  return t.toISOString().slice(0, 16).replace('T', ' ') + ' UTC'
}

export function trustLabel(trust: string): string {
  if (trust === 'approved') return 'Approved by a maintainer'
  if (trust === 'cited') return 'Cited, not verified: a source link was supplied but never checked'
  return 'Unverified: nobody has vouched for this'
}

export function trustText(trust: string): string {
  if (trust === 'approved') return 'Approved'
  if (trust === 'cited') return 'Cited · not verified'
  return 'Unverified'
}

export function first(s: string | undefined, n: number): string {
  if (!s) return ''
  const r = Array.from(s)
  return r.length <= n ? s : r.slice(0, n).join('') + '…'
}

export function fixed(n: number | undefined, digits = 2): string {
  return typeof n === 'number' ? n.toFixed(digits) : ''
}

export function plural(n: number, one: string, many: string): string {
  return n === 1 ? one : many
}

/** Unsafe URL schemes, never rendered as links whatever the server says. */
const blockedSchemes = new Set(['javascript:', 'data:', 'vbscript:', 'file:', 'blob:'])

/** The href to render, or undefined to render the link as text only. */
export function safeHref(href: string | undefined): string | undefined {
  if (!href) return undefined
  if (/[\u0000- \u007f]/.test(href)) return undefined
  let u: URL
  try {
    u = new URL(href)
  } catch {
    return undefined
  }
  if (blockedSchemes.has(u.protocol.toLowerCase())) return undefined
  return href
}
