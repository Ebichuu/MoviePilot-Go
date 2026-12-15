import { defineStore } from 'pinia'
import { ref } from 'vue'
import { apiGet } from '@/api/client'

export interface UIMeta {
  current: string
  default: string
  next_available: boolean
  legacy_available: boolean
  version: string
}

export interface ShellCounters {
  subscribeCount: number
  downloadingCount: number
  downloadSpeedBytes: number
  sitesFault: boolean
  localFreeBytes: number
  localTotalBytes: number
}

export const useUIStore = defineStore('ui', () => {
  const meta = ref<UIMeta>({
    current: 'next',
    default: 'next',
    next_available: true,
    legacy_available: false,
    version: 'v1.0.0',
  })

  const counters = ref<ShellCounters>({
    subscribeCount: 0,
    downloadingCount: 0,
    downloadSpeedBytes: 0,
    sitesFault: false,
    localFreeBytes: 0,
    localTotalBytes: 0,
  })

  async function loadUIMeta() {
    try {
      const res = await apiGet<UIMeta>('/system/ui', undefined, { skipAuth: true })
      if (res && typeof res === 'object') {
        meta.value = { ...meta.value, ...res }
      }
    } catch {
      // keep defaults
    }
  }

  async function refreshShellCounters() {
    try {
      const [today, storage] = await Promise.allSettled([
        apiGet<{
          pipeline?: {
            sites_ok?: number
            sites_total?: number
            subscribe_count?: number
            downloading_count?: number
            download_speed?: number
          }
        }>('/dashboard/today'),
        apiGet<
          | [number, number]
          | {
              used?: number
              total?: number
              available?: number
              used_storage?: number
              total_storage?: number
            }
        >('/dashboard/storage'),
      ])

      if (today.status === 'fulfilled' && today.value?.pipeline) {
        const p = today.value.pipeline
        counters.value.subscribeCount = p.subscribe_count ?? counters.value.subscribeCount
        counters.value.downloadingCount = p.downloading_count ?? counters.value.downloadingCount
        counters.value.downloadSpeedBytes = p.download_speed ?? counters.value.downloadSpeedBytes
        counters.value.sitesFault = (p.sites_total ?? 0) > (p.sites_ok ?? 0)
      }

      if (storage.status === 'fulfilled' && storage.value) {
        const s = storage.value
        if (Array.isArray(s) && s.length >= 2) {
          const [used, total] = s
          counters.value.localTotalBytes = Number(total) || 0
          counters.value.localFreeBytes = Math.max(0, (Number(total) || 0) - (Number(used) || 0))
        } else if (typeof s === 'object' && !Array.isArray(s)) {
          const total = Number(s.total_storage ?? s.total) || 0
          const used = Number(s.used_storage ?? s.used) || 0
          const avail = s.available !== undefined ? Number(s.available) : Math.max(0, total - used)
          counters.value.localTotalBytes = total
          counters.value.localFreeBytes = avail
        }
      }
    } catch {
      // non-fatal shell polling error
    }
  }

  return { meta, counters, loadUIMeta, refreshShellCounters }
})
