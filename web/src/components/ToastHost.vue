<script setup lang="ts">
import { useToastStore } from '@/stores/toast'

const toast = useToastStore()
</script>

<template>
  <div v-show="toast.visible" class="mp-toast" role="status" aria-live="polite">
    {{ toast.message }}
  </div>
</template>
