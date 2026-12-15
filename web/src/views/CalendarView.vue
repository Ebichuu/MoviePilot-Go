<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiGet } from '@/api/client'

interface CalItem {
  subscribe_id?: number
  media_key?: string
  title: string
  poster?: string
  type: string
  episode_text?: string
  air_date: string
  status: string
  arrived_at?: string
  quality?: string
}

interface CalDay {
  date: string
  day_num: number
  weekday: number
  is_today: boolean
  items: CalItem[]
}

const router = useRouter()
const viewMode = ref<'week' | 'month'>('week')
const anchorDate = ref(new Date())
const loading = ref(true)
const days = ref<CalDay[]>([])

const weekHeader = ['周一', '周二', '周三', '周四', '周五', '周六', '周日']

function formatYMD(d: Date): string {
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const dd = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${dd}`
}

const rangeRange = computed(() => {
  const d = new Date(anchorDate.value)
  if (viewMode.value === 'week') {
    const wd = d.getDay() === 0 ? 7 : d.getDay()
    const mon = new Date(d.getFullYear(), d.getMonth(), d.getDate() - (wd - 1))
    const sun = new Date(mon.getFullYear(), mon.getMonth(), mon.getDate() + 6)
    return { start: formatYMD(mon), end: formatYMD(sun) }
  }
  const first = new Date(d.getFullYear(), d.getMonth(), 1)
  const last = new Date(d.getFullYear(), d.getMonth() + 1, 0)
  return { start: formatYMD(first), end: formatYMD(last) }
})

const rangeLabel = computed(() => {
  const d = anchorDate.value
  if (viewMode.value === 'month') {
    return `${d.getFullYear()} 年 ${d.getMonth() + 1} 月`
  }
  return `${rangeRange.value.start} ～ ${rangeRange.value.end}`
})

async function loadCalendar() {
  loading.value = true
  try {
    const res = await apiGet<{ days?: CalDay[] }>('/subscribe/calendar', rangeRange.value)
    days.value = res?.days || []
  } finally {
    loading.value = false
  }
}

function shift(delta: number) {
  const d = new Date(anchorDate.value)
  if (viewMode.value === 'week') d.setDate(d.getDate() + delta * 7)
  else d.setMonth(d.getMonth() + delta)
  anchorDate.value = d
  loadCalendar()
}

function goToday() {
  anchorDate.value = new Date()
  loadCalendar()
}

function openItem(it: CalItem) {
  if (it.media_key) {
    router.push(`/media/${encodeURIComponent(it.media_key)}`)
  } else if (it.subscribe_id) {
    router.push({ path: '/subscriptions', query: { id: String(it.subscribe_id) } })
  }
}

onMounted(loadCalendar)
</script>

<template>
  <AppShell title="日历">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button type="button" :class="{ on: viewMode === 'week' }" @click="viewMode = 'week'; loadCalendar()">周视图</button>
        <button type="button" :class="{ on: viewMode === 'month' }" @click="viewMode = 'month'; loadCalendar()">月视图</button>
      </div>
      <div class="row">
        <button type="button" class="icon" aria-label="上一周期" @click="shift(-1)">
          <AppIcon name="left" />
        </button>
        <b>{{ rangeLabel }}</b>
        <button type="button" class="icon" aria-label="下一周期" @click="shift(1)">
          <AppIcon name="right" />
        </button>
        <button type="button" class="btn" @click="goToday">回到今天</button>
      </div>
    </div>

    <div v-if="loading" class="panel empty">正在加载更新日历…</div>
    <div v-else class="cal-grid" :class="viewMode">
      <div v-for="(day, idx) in days" :key="day.date" class="panel cal-cell" :class="{ today: day.is_today }">
        <div class="between cell-head">
          <span class="sub">{{ weekHeader[(day.weekday === 0 ? 6 : day.weekday - 1)] || weekHeader[idx % 7] }}</span>
          <b :class="{ gold: day.is_today }">{{ day.day_num }}</b>
        </div>
        <div v-if="day.items.length === 0" class="sub" style="font-size: 12px; opacity: 0.6">无更新</div>
        <button
          v-for="(it, i) in day.items"
          :key="i"
          type="button"
          class="cal-item"
          @click="openItem(it)"
        >
          <PosterImg :src="it.poster" :alt="it.title" class="cal-poster" />
          <span class="grow">
            <b class="clip">{{ it.title }}</b>
            <small class="clip cal-meta">
              {{ it.episode_text || it.type }} ·
              <span :class="it.status === 'arrived' ? 'ok' : it.status === 'aired' ? 'gold' : 'sub'">
                {{ it.status === 'arrived' ? (it.arrived_at || '已入库') : it.status === 'aired' ? '已播出' : '待播出' }}
              </span>
            </small>
          </span>
        </button>
      </div>
    </div>
  </AppShell>
</template>

<style scoped>
.cal-grid {
  display: grid;
  grid-template-columns: repeat(7, minmax(0, 1fr));
  gap: 10px;
}
.cal-cell {
  padding: 12px;
  min-height: 150px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.cal-cell.today {
  outline: 1px solid var(--brand);
}
.cell-head { padding-bottom: 6px; border-bottom: 1px solid var(--line); }
.cal-item {
  width: 100%;
  justify-content: flex-start;
  gap: 8px;
  padding: 5px;
  border-radius: 8px;
  background: var(--raised);
  font-size: 12px;
}
.cal-item:hover { background: var(--pressed); }
.cal-poster { width: 28px; }
.cal-meta { font-size: 11px; white-space: nowrap; }
@media (max-width: 960px) {
  .cal-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 520px) {
  .cal-grid { grid-template-columns: 1fr; }
}
</style>
