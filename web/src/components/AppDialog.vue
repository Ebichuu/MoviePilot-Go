<script setup lang="ts">
import { ref, watch, nextTick, onBeforeUnmount } from 'vue'
import AppIcon from './AppIcon.vue'

const props = defineProps<{
  open: boolean
  title: string
  wide?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const dlgRef = ref<HTMLDialogElement | null>(null)

function syncDialog(show: boolean) {
  const dlg = dlgRef.value
  if (!dlg) return
  if (show) {
    if (!dlg.open) {
      dlg.showModal()
    }
    nextTick(() => {
      const firstField = dlg.querySelector<HTMLElement>(
        ':is(input:not([type="hidden"]), select, textarea):not(:disabled):not([hidden])',
      )
      if (firstField) {
        firstField.focus({ preventScroll: true })
      } else {
        dlg.focus({ preventScroll: true })
      }
      dlg.scrollTop = 0
    })
  } else if (dlg.open) {
    dlg.close()
  }
}

watch(
  () => props.open,
  (val) => {
    nextTick(() => syncDialog(val))
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  if (dlgRef.value?.open) {
    dlgRef.value.close()
  }
})

function onCancel(e: Event) {
  e.preventDefault()
  emit('close')
}

function onBackdropClick(e: MouseEvent) {
  const dlg = dlgRef.value
  if (!dlg || e.target !== dlg) return
  const b = dlg.getBoundingClientRect()
  if (e.clientX < b.left || e.clientX > b.right || e.clientY < b.top || e.clientY > b.bottom) {
    emit('close')
  }
}
</script>

<template>
  <dialog
    ref="dlgRef"
    class="mp-dialog"
    :class="{ wide }"
    tabindex="-1"
    @cancel="onCancel"
    @click="onBackdropClick"
  >
    <div class="title">
      <h2>{{ title }}</h2>
      <button type="button" class="icon" aria-label="关闭" title="关闭" @click="emit('close')">
        <AppIcon name="close" />
      </button>
    </div>
    <div class="inner">
      <slot />
    </div>
  </dialog>
</template>
