import { ref, computed } from 'vue'

export type ThemePreference = 'system' | 'light' | 'dark'

const THEME_STORAGE_KEY = 'aimili-gateway:theme:v1'
const preference = ref<ThemePreference>('system')
const systemDark = ref(false)
let initialized = false

function readStoredPreference(): ThemePreference {
  try {
    const raw = localStorage.getItem(THEME_STORAGE_KEY)
    if (raw === 'light' || raw === 'dark' || raw === 'system') return raw
  } catch { /* ignore storage restrictions */ }
  return 'system'
}

function applyThemeToDocument(pref: ThemePreference): void {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  if (pref === 'system') {
    root.removeAttribute('data-theme')
  } else {
    root.setAttribute('data-theme', pref)
  }
}

export function initTheme(): void {
  if (initialized) return
  initialized = true
  preference.value = readStoredPreference()
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    const media = window.matchMedia('(prefers-color-scheme: dark)')
    systemDark.value = media.matches
    const onChange = (event: MediaQueryListEvent) => {
      systemDark.value = event.matches
    }
    if (typeof media.addEventListener === 'function') {
      media.addEventListener('change', onChange)
    }
  }
  applyThemeToDocument(preference.value)
}

export function useTheme() {
  initTheme()
  const resolvedTheme = computed<'light' | 'dark'>(() =>
    preference.value === 'system' ? (systemDark.value ? 'dark' : 'light') : preference.value,
  )

  function setTheme(next: ThemePreference): void {
    preference.value = next
    try {
      localStorage.setItem(THEME_STORAGE_KEY, next)
    } catch { /* ignore */ }
    applyThemeToDocument(next)
  }

  function cycleTheme(): void {
    const order: ThemePreference[] = ['system', 'light', 'dark']
    const idx = order.indexOf(preference.value)
    setTheme(order[(idx + 1) % order.length])
  }

  return { preference, resolvedTheme, setTheme, cycleTheme }
}
