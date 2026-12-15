<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiGet, apiPost } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface DiscoverMedia {
  tmdb_id?: number
  douban_id?: string
  bangumi_id?: number
  title: string
  year?: string
  type?: string
  poster_path?: string
  vote_average?: number
  release_date?: string
  overview?: string
}

interface ExistsBadge {
  exists: boolean
  owned_episodes?: number
  subscribe_state?: string
}

const router = useRouter()
const toast = useToastStore()

const source = ref<'tmdb_trending' | 'tmdb_movies' | 'tmdb_tvs' | 'douban_movies' | 'douban_tvs' | 'bangumi'>('tmdb_trending')
const loading = ref(true)
const items = ref<DiscoverMedia[]>([])
const upcoming = ref<DiscoverMedia[]>([])
const existsMap = ref<Record<string, ExistsBadge>>({})
const page = ref(1)

const sourceTabs = [
  { key: 'tmdb_trending' as const, label: '热门趋势' },
  { key: 'tmdb_movies' as const, label: 'TMDB 电影' },
  { key: 'tmdb_tvs' as const, label: 'TMDB 剧集' },
  { key: 'douban_movies' as const, label: '豆瓣电影' },
  { key: 'douban_tvs' as const, label: '豆瓣剧集' },
  { key: 'bangumi' as const, label: 'Bangumi 番剧' },
]

function itemKey(m: DiscoverMedia): string {
  if (m.tmdb_id) return `tmdb:${m.tmdb_id}`
  if (m.douban_id) return `douban:${m.douban_id}`
  if (m.bangumi_id) return `bangumi:${m.bangumi_id}`
  return m.title
}

async function loadDiscover() {
  loading.value = true
  try {
    const endpoint =
      source.value === 'tmdb_trending'
        ? '/recommend/tmdb_trending'
        : `/discover/${source.value}`
    const list = await apiGet<DiscoverMedia[]>(endpoint, { page: page.value })
    items.value = Array.isArray(list) ? list : []
    await batchCheckExists(items.value)
  } catch {
    items.value = []
  } finally {
    loading.value = false
  }
}

async function loadUpcoming() {
  try {
    const list = await apiGet<DiscoverMedia[]>('/recommend/bangumi_calendar')
    if (Array.isArray(list) && list.length > 0) {
      upcoming.value = list.slice(0, 10)
      return
    }
  } catch {
    // fallback
  }
  try {
    const list = await apiGet<DiscoverMedia[]>('/recommend/tmdb_movies')
    upcoming.value = Array.isArray(list) ? list.slice(0, 8) : []
  } catch {
    upcoming.value = []
  }
}

async function loadSubscribedKeys() {
  try {
    const subs = await apiGet<Array<{ tmdbid?: number; doubanid?: string; bangumiid?: number; name?: string; state?: string }>>('/subscribe')
    if (!Array.isArray(subs)) return
    const nextMap = { ...existsMap.value }
    for (const s of subs) {
      const st = s.state || 'R'
      const keys: string[] = []
      if (s.tmdbid) keys.push(`tmdb:${s.tmdbid}`)
      if (s.doubanid) keys.push(`douban:${s.doubanid}`)
      if (s.bangumiid) keys.push(`bangumi:${s.bangumiid}`)
      if (s.name) keys.push(s.name)
      for (const k of keys) {
        nextMap[k] = { ...(nextMap[k] || { exists: false }), subscribe_state: st }
      }
    }
    existsMap.value = nextMap
  } catch {
    // optional
  }
}

async function batchCheckExists(list: DiscoverMedia[]) {
  if (list.length === 0) return
  try {
    const res = await apiPost<{ results?: Record<string, ExistsBadge> }>('/mediaserver/exists_batch', {
      items: list.slice(0, 60).map((m) => ({
        key: itemKey(m),
        tmdbid: m.tmdb_id || 0,
        title: m.title,
        year: m.year || '',
        type: m.type || '',
      })),
    })
    if (res?.results) {
      const merged = { ...existsMap.value }
      for (const [k, v] of Object.entries(res.results)) {
        merged[k] = { ...(merged[k] || { exists: false }), ...v }
      }
      existsMap.value = merged
    }
  } catch {
    // optional
  }
}

async function quickSubscribe(m: DiscoverMedia) {
  try {
    await apiPost('/subscribe', {
      name: m.title,
      year: m.year || '',
      type: m.type || (source.value.includes('movie') ? '电影' : '电视剧'),
      tmdbid: m.tmdb_id || undefined,
      doubanid: m.douban_id || undefined,
      bangumiid: m.bangumi_id || undefined,
      season: (m.type || '').includes('电影') ? 0 : 1,
    })
    toast.show(`已添加订阅：${m.title}`)
    existsMap.value[itemKey(m)] = {
      ...(existsMap.value[itemKey(m)] || { exists: false }),
      subscribe_state: 'R',
    }
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '添加订阅失败')
  }
}

function openDetail(m: DiscoverMedia) {
  const key = itemKey(m)
  router.push({ path: `/media/${encodeURIComponent(key)}`, query: m.type ? { type: m.type } : undefined })
}

function switchSource(s: typeof source.value) {
  source.value = s
  page.value = 1
  loadDiscover()
}

onMounted(() => {
  loadSubscribedKeys()
  loadDiscover()
  loadUpcoming()
})
</script>

<template>
  <AppShell title="发现">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button
          v-for="t in sourceTabs"
          :key="t.key"
          type="button"
          :class="{ on: source === t.key }"
          @click="switchSource(t.key)"
        >
          {{ t.label }}
        </button>
      </div>
    </div>

    <div class="discover-layout">
      <div>
        <div v-if="loading" class="panel empty">正在加载推荐片单…</div>
        <div v-else-if="items.length === 0" class="panel empty">
          当前来源暂未返回作品（请确认 TMDB / 网络代理配置）。
        </div>
        <div v-else class="poster-grid-4">
          <article v-for="m in items" :key="itemKey(m)" class="panel media-card">
            <button type="button" class="card-cover" @click="openDetail(m)">
              <PosterImg :src="m.poster_path" :alt="m.title" class="wall-poster" />
              <span v-if="existsMap[itemKey(m)]?.exists" class="badge ok">已入库</span>
              <span v-else-if="existsMap[itemKey(m)]?.subscribe_state" class="badge gold">已订阅</span>
              <span v-if="m.vote_average" class="score">{{ Number(m.vote_average).toFixed(1) }}</span>
            </button>
            <div class="card-body">
              <b class="clip" :title="m.title">{{ m.title }}</b>
              <div class="between" style="margin-top: 6px">
                <small>{{ [m.year, m.type].filter(Boolean).join(' · ') || '影视' }}</small>
                <button
                  v-if="!existsMap[itemKey(m)]?.subscribe_state"
                  type="button"
                  class="mutebtn tiny-btn"
                  @click="quickSubscribe(m)"
                >
                  + 订阅
                </button>
              </div>
            </div>
          </article>
        </div>

        <div v-if="items.length > 0" class="between" style="margin-top: 18px">
          <button type="button" class="btn" :disabled="page <= 1" @click="page--; loadDiscover()">上一页</button>
          <span class="sub">第 {{ page }} 页</span>
          <button type="button" class="btn" @click="page++; loadDiscover()">下一页</button>
        </div>
      </div>

      <!-- 右侧：近期上映与开播 -->
      <aside class="panel upcoming-pane" aria-label="近期上映与开播">
        <div class="between" style="margin-bottom: 10px">
          <h3>近期上映与开播</h3>
          <router-link to="/calendar" class="link">日历</router-link>
        </div>
        <div v-if="upcoming.length === 0" class="empty">暂无近期开播日程</div>
        <button
          v-for="u in upcoming"
          :key="itemKey(u)"
          type="button"
          class="line"
          @click="openDetail(u)"
        >
          <PosterImg :src="u.poster_path" :alt="u.title" />
          <span class="grow">
            <b class="clip">{{ u.title }}</b>
            <small>{{ u.release_date || u.year || '即将上线' }}</small>
          </span>
        </button>
      </aside>
    </div>
  </AppShell>
</template>

<style scoped>
.discover-layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 300px;
  gap: 20px;
  align-items: start;
}
.media-card {
  overflow: hidden;
  display: flex;
  flex-direction: column;
}
.card-cover {
  position: relative;
  display: block;
  width: 100%;
  aspect-ratio: 2 / 3;
  overflow: hidden;
}
.wall-poster {
  width: 100%;
  height: 100%;
  border-radius: 0;
}
.badge {
  position: absolute;
  top: 8px;
  left: 8px;
  padding: 2px 8px;
  border-radius: 6px;
  font-size: 11px;
  font-weight: 700;
  background: var(--card);
}
.score {
  position: absolute;
  top: 8px;
  right: 8px;
  padding: 2px 7px;
  border-radius: 6px;
  font-size: 12px;
  font-weight: 700;
  background: rgba(7, 8, 11, 0.78);
  color: var(--brand);
}
.card-body { padding: 10px 12px 12px; }
.tiny-btn { min-height: 26px; padding: 3px 9px; font-size: 12px; }
.upcoming-pane { padding: 16px 18px; }
@media (max-width: 1100px) {
  .discover-layout { grid-template-columns: 1fr; }
}
</style>
