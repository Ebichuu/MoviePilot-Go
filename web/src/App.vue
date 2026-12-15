<script setup lang="ts">
import { onMounted } from 'vue'
import ToastHost from '@/components/ToastHost.vue'
import { useThemeStore } from '@/stores/theme'
import { useUIStore } from '@/stores/ui'
import { cleanupLegacyServiceWorkers } from '@/api/client'

const theme = useThemeStore()
const ui = useUIStore()

onMounted(() => {
  theme.init()
  ui.loadUIMeta()
  cleanupLegacyServiceWorkers()
})
</script>

<template>
  <router-view />
  <ToastHost />
</template>
