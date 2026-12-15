<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{
  name: string
  size?: number
}>()

const ICON_PATHS: Record<string, string> = {
  home: 'M3 10 12 3l9 7v10h-6v-7H9v7H3Z',
  compass: 'M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Zm-6-4-6 2-2 6 6-2Z',
  bookmark: 'M6 3h12a1 1 0 0 1 1 1v17l-7-4-7 4V4a1 1 0 0 1 1-1Z',
  search: 'M17 17l5 5M19 10.5a8.5 8.5 0 1 1-17 0 8.5 8.5 0 1 1 17 0Z',
  down: 'M12 3v12m-5-5 5 5 5-5M4 16v4h16v-4',
  up: 'M12 15V3m-5 5 5-5 5 5M4 16v4h16v-4',
  stack: 'm3 7 9-4 9 4-9 4ZM3 12l9 4 9-4M3 17l9 4 9-4',
  globe: 'M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0ZM2 12h20M12 2q-9 10 0 20 9-10 0-20Z',
  clock: 'M3 6v5h5M3 11a9 9 0 1 1 2 7M12 7v5l3 2',
  cal: 'M4 5h16v16H4ZM4 10h16M8 3v4m8-4v4m-8 7h2m4 0h2m-8 3h2',
  settings: 'M3 6h5m4 0h9M3 12h11m4 0h3M3 18h3m4 0h11M12 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0Zm6 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0Zm-8 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0Z',
  files: 'M3 19V5h7l2 3h9v11H3ZM3 11h18',
  plugins: 'M8 3v5m8-5v5M5 8h14v3a7 7 0 0 1-14 0ZM12 18v3',
  flows: 'M3 3h6v6H3zM15 15h6v6h-6zM6 9v6q0 3 3 3h6M13 6h5v5',
  system: 'M3 5h18v13H3zM2 12h5l2-4 4 7 2-3h7M9 21h6',
  account: 'M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0ZM15 9a3 3 0 1 1-6 0 3 3 0 0 1 6 0ZM5 19a7.5 7.5 0 0 1 14 0',
  disk: 'M2 14l3-10h14l3 10v6H2ZM2 14h20m-16 3h1m3 0h1',
  right: 'm9 6 6 6-6 6',
  left: 'm15 6-6 6 6 6',
  chev: 'm6 9 6 6 6-6',
  close: 'm6 6 12 12M18 6 6 18',
  ok: 'M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Zm-15 0 3 3 7-7',
  alert: 'M12 9v4m0 4h.01M10.3 3.9 1.8 18.4A2 2 0 0 0 3.5 21h17a2 2 0 0 0 1.7-2.6L13.7 3.9a2 2 0 0 0-3.4 0Z',
  plus: 'M12 4v16M4 12h16',
  sun: 'M17 12a5 5 0 1 1-10 0 5 5 0 0 1 10 0ZM12 1v2m0 18v2M1 12h2m18 0h2M4 4l2 2m12 12 2 2M4 20l2-2M18 6l2-2',
  moon: 'M20.8 14A9 9 0 0 1 10 3.2a9 9 0 1 0 10.8 10.8Z',
  more: 'M5 12h.1m6.9 0h.1m6.9 0h.1',
  grid: 'M3 3h7v7H3Zm11 0h7v7h-7ZM3 14h7v7H3Zm11 0h7v7h-7Z',
  list: 'M4 5h16M4 12h16M4 19h16',
  refresh: 'M21 12a9 9 0 1 1-2.6-6.4L21 8m0-5v5h-5',
  trash: 'M3 6h18M8 6V4h8v2m-9 0 1 14h8l1-14M10 11v6m4-6v6',
  pause: 'M7 5h3v14H7zm7 0h3v14h-3z',
  share: 'M18 8a3 3 0 1 0-2.8-4M6 15a3 3 0 1 0 2.8-4m6.4 6a3 3 0 1 0 2.8-4M8.6 13.5l6.8 3.9m-.1-10.8-6.7 3.9',
  key: 'M15 7a4 4 0 1 1-3.4 6.1L4 20v-3h3v-3h3l1.6-1.6A4 4 0 0 1 15 7Z',
  shield: 'M12 2 4 5v6c0 5.5 3.4 10.7 8 12 4.6-1.3 8-6.5 8-12V5l-8-3Z',
  filter: 'M3 4h18l-7 8v7l-4-2v-5L3 4Z',
  folder: 'M3 19V5h7l2 3h9v11H3Z',
  file: 'M6 3h8l5 5v13H6V3Zm8 0v5h5',
  edit: 'M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5Z',
  check: 'M5 13l4 4L19 7',
  copy: 'M9 9h10v10H9zM5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1',
  logout: 'M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4m7 14 5-5-5-5m5 5H9',
}

const d = computed(() => ICON_PATHS[props.name] || ICON_PATHS.more)
const strokeWidth = computed(() => (props.name === 'more' ? 4 : 1.75))
const styleObj = computed(() =>
  props.size ? { width: `${props.size}px`, height: `${props.size}px` } : undefined,
)
</script>

<template>
  <svg
    aria-hidden="true"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-linecap="round"
    stroke-linejoin="round"
    :stroke-width="strokeWidth"
    :style="styleObj"
  >
    <path :d="d" />
  </svg>
</template>
