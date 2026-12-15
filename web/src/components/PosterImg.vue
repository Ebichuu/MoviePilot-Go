<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { proxyImageUrl } from '@/api/client'

const props = defineProps<{
  src?: string | null
  alt?: string
  kind?: 'poster' | 'backdrop'
}>()

const failed = ref(false)
watch(
  () => props.src,
  () => {
    failed.value = false
  },
)

const resolvedSrc = computed(() => {
  if (failed.value) return fallbackSvg.value
  const url = proxyImageUrl(props.src)
  return url || fallbackSvg.value
})

const fallbackSvg = computed(() => {
  const label = (props.alt || 'MP').trim().slice(0, 2) || 'MP'
  const w = props.kind === 'backdrop' ? 320 : 120
  const h = props.kind === 'backdrop' ? 180 : 180
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="#1c1f27"/><stop offset="100%" stop-color="#12141a"/></linearGradient></defs><rect width="${w}" height="${h}" fill="url(#g)"/><text x="50%" y="52%" dominant-baseline="middle" text-anchor="middle" fill="#c4c5ce" font-family="Segoe UI,PingFang SC,sans-serif" font-size="${props.kind === 'backdrop' ? 22 : 24}" font-weight="600">${label.replace(/[<>&"]/g, '')}</text></svg>`
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
})
</script>

<template>
  <img
    :class="kind === 'backdrop' ? 'shot' : 'poster'"
    :src="resolvedSrc"
    :alt="alt || '封面'"
    loading="lazy"
    @error="failed = true"
  />
</template>
