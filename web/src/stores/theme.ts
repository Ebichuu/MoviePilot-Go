import { defineStore } from 'pinia'
import { ref } from 'vue'

const THEME_KEY = 'mpgo.theme'

export const useThemeStore = defineStore('theme', () => {
  const isLight = ref(false)

  function init() {
    let light = false
    try {
      const saved = localStorage.getItem(THEME_KEY)
      if (saved === 'light') light = true
      const params = new URLSearchParams(window.location.search)
      if (params.get('theme') === 'light') light = true
      if (params.get('theme') === 'dark') light = false
    } catch {
      // ignore
    }
    apply(light, false)
  }

  function apply(light: boolean, persist = true) {
    isLight.value = light
    if (typeof document !== 'undefined') {
      document.documentElement.classList.toggle('light', light)
    }
    if (persist) {
      try {
        localStorage.setItem(THEME_KEY, light ? 'light' : 'dark')
      } catch {
        // ignore
      }
    }
  }

  function toggle() {
    apply(!isLight.value, true)
  }

  return { isLight, init, apply, toggle }
})
