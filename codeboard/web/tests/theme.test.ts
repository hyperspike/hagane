import { beforeEach, describe, expect, it, vi } from 'vitest'

// theme.ts reads storage and the media query when loaded, so each test
// loads a fresh copy.
async function load(dark: boolean, saved?: string) {
  vi.resetModules()
  window.localStorage.clear()
  if (saved) window.localStorage.setItem('codeboard.theme', saved)
  window.matchMedia = ((q: string) => ({ matches: dark, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  const m = await import('@/lib/theme')
  m.installTheme()
  return m
}

beforeEach(() => {
  delete document.documentElement.dataset.theme
})

describe('theme', () => {
  it('follows the system until a theme is chosen', async () => {
    const m = await load(true)
    expect(m.theme.value).toBe('dark')
    expect(document.documentElement.dataset.theme).toBeUndefined()
  })

  it('toggles to the opposite of the system theme and remembers it', async () => {
    const m = await load(true)
    m.toggleTheme()
    expect(m.theme.value).toBe('light')
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(window.localStorage.getItem('codeboard.theme')).toBe('light')
    m.toggleTheme()
    expect(document.documentElement.dataset.theme).toBe('dark')
  })

  it('applies a saved choice over the system and ignores junk', async () => {
    let m = await load(false, 'dark')
    expect(m.theme.value).toBe('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
    delete document.documentElement.dataset.theme
    m = await load(false, 'purple')
    expect(m.theme.value).toBe('light')
    expect(document.documentElement.dataset.theme).toBeUndefined()
  })
})
