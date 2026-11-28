import { describe, expect, it } from 'vitest'
import { deriveBase } from '@/lib/base'
import { safeHref, ago } from '@/lib/format'

describe('deriveBase', () => {
  it('derives /portal from <base href="/portal/">', () => {
    expect(deriveBase('https://cb.example.com/portal/')).toBe('/portal')
  })
  it('derives "" at the root', () => {
    expect(deriveBase('https://cb.example.com/')).toBe('')
  })
  it('handles deeper base paths', () => {
    expect(deriveBase('https://cb.example.com/tools/codeboard/')).toBe('/tools/codeboard')
  })
  it('maps the unreplaced placeholder', () => {
    expect(deriveBase('http://localhost:5173/__CODEBOARD_BASE__/', true)).toBe('/portal')
    expect(deriveBase('http://localhost:5173/__CODEBOARD_BASE__/', false)).toBe('')
  })
})

describe('safeHref', () => {
  it('allows http, https and mailto', () => {
    expect(safeHref('https://a.example/x')).toBe('https://a.example/x')
    expect(safeHref('mailto:a@example.com')).toBe('mailto:a@example.com')
  })
  it('drops script and data URLs', () => {
    expect(safeHref('javascript:alert(1)')).toBeUndefined()
    expect(safeHref(' javascript:alert(1)')).toBeUndefined()
    expect(safeHref('data:text/html,x')).toBeUndefined()
    expect(safeHref('vbscript:x')).toBeUndefined()
    expect(safeHref('/relative')).toBeUndefined()
  })
})

describe('ago', () => {
  it('matches the portal', () => {
    const now = new Date('2026-11-27T12:00:00Z')
    expect(ago('2026-11-27T11:59:30Z', now)).toBe('just now')
    expect(ago('2026-11-27T11:30:00Z', now)).toBe('30 min ago')
    expect(ago('2026-11-26T12:00:00Z', now)).toBe('24 h ago')
    expect(ago('2026-11-01T12:00:00Z', now)).toBe('26 days ago')
    expect(ago('2025-01-02T12:00:00Z', now)).toBe('2025-01-02')
  })
})
