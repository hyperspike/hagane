import { ref } from 'vue'

// The colour theme. With no saved choice the page follows the system's
// prefers-color-scheme; choosing one sets data-theme on <html>, which the
// stylesheets honour over the media query, and remembers it in this browser.

export type Theme = 'light' | 'dark'

const key = 'codeboard.theme'
const media = typeof window !== 'undefined' && typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-color-scheme: dark)') : null

function saved(): Theme | null {
  try {
    const v = window.localStorage.getItem(key)
    return v === 'light' || v === 'dark' ? v : null
  } catch {
    return null
  }
}

function system(): Theme {
  return media?.matches ? 'dark' : 'light'
}

const choice = ref<Theme | null>(saved())

// theme is the theme in effect, whether chosen or from the system.
export const theme = ref<Theme>(choice.value ?? system())

function apply() {
  const root = document.documentElement
  if (choice.value) root.dataset.theme = choice.value
  else delete root.dataset.theme
  theme.value = choice.value ?? system()
}

media?.addEventListener('change', apply)

export function setTheme(t: Theme) {
  choice.value = t
  try {
    window.localStorage.setItem(key, t)
  } catch {
    // Storage may be unavailable (private mode); the choice lasts this page.
  }
  apply()
}

export function toggleTheme() {
  setTheme(theme.value === 'dark' ? 'light' : 'dark')
}

// installTheme applies the saved choice; call it before mounting.
export function installTheme() {
  apply()
}
