import { beforeEach, expect, it } from 'vitest'
import { useTheme } from './useTheme'

beforeEach(() => {
  localStorage.clear()
  document.documentElement.removeAttribute('data-theme')
})

it('switches between light, dark, and system themes and persists preference', () => {
  const { preference, setTheme, cycleTheme } = useTheme()
  setTheme('dark')
  expect(preference.value).toBe('dark')
  expect(document.documentElement.getAttribute('data-theme')).toBe('dark')
  expect(localStorage.getItem('aimili-gateway:theme:v1')).toBe('dark')

  setTheme('light')
  expect(document.documentElement.getAttribute('data-theme')).toBe('light')

  cycleTheme()
  expect(preference.value).toBe('dark')

  setTheme('system')
  expect(document.documentElement.hasAttribute('data-theme')).toBe(false)
})
