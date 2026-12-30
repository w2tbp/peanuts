import { computed, ref } from 'vue'
import { defineStore } from 'pinia'

type ThemeMode = 'dark' | 'light'

const THEME_KEY = 'peanuts.theme'

function initialMode(): ThemeMode {
  const saved = localStorage.getItem(THEME_KEY)
  return saved === 'light' ? 'light' : 'dark'
}

export const useThemeStore = defineStore('theme', () => {
  const mode = ref<ThemeMode>(initialMode())
  const isDark = computed(() => mode.value === 'dark')

  function apply() {
    const root = document.documentElement
    root.classList.toggle('theme-dark', mode.value === 'dark')
    root.classList.toggle('theme-light', mode.value === 'light')
  }

  function toggle() {
    mode.value = mode.value === 'dark' ? 'light' : 'dark'
    localStorage.setItem(THEME_KEY, mode.value)
    apply()
  }

  return { mode, isDark, toggle, apply }
})
