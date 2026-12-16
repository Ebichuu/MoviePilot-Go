<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppDialog from '@/components/AppDialog.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiGet, formatBytes } from '@/api/client'

interface LibraryWork {
  media_key: string
  tmdbid?: number
  title: string
  year?: string
  type: string
  category?: string
  poster?: string
  seasons_summary?: string
  total_episodes: number
  owned_episodes: number
  missing_episodes: number
  resolutions: string[]
  size_bytes: number
  last_added_at?: string
  subscribe_state?: string
  path?: string
}

interface LibraryFile {
  season: number
  episode: number
  path: string
  filename: string
  size_bytes: number
  resolution?: string
  source?: string
  codec?: string
  added_at?: string
}

const router = useRouter()
const loading = ref(true)
const items = ref<LibraryWork[]>([])
const total = ref(0)
const summary = ref({
  tv_count: 0,
  tv_episodes: 0,
  movie_count: 0,
  movie_size_bytes: 0,
  anime_count: 0,
  anime_episodes: 0,
  missing_show_count: 0,
})

const typeFilter = ref('全部')
const resolutionFilter = ref('')
const missingOnly = ref(false)
const sortBy = ref('recent')
const keyword = ref('')
const page = ref(1)
const pageSize = 30
const totalPages = computed(() => Math.max(1, Math.ceil(total.value / pageSize)))

const selectedWork = ref<LibraryWork | null>(null)
const detailFiles = ref<LibraryFile[]>([])
const loadingDetail = ref(false)

async function loadLibrary() {
  loading.value = true
  try {
    const res = await apiGet<{
      summary: typeof summary.value
      total: number
      items: LibraryWork[]
    }>('/library/items', {
      type: typeFilter.value === '全部' ? undefined : typeFilter.value,
      q: keyword.value.trim() || undefined,
      resolution: resolutionFilter.value || undefined,
      missing_only: missingOnly.value ? true : undefined,
      sort: sortBy.value,
      page: page.value,
      count: pageSize,
    })
    items.value = res?.items || []
    total.value = res?.total || 0
    if (res?.summary) summary.value = res.summary
  } finally {
    loading.value = false
  }
}

async function openWorkDrawer(w: LibraryWork) {
  selectedWork.value = w
  loadingDetail.value = true
  detailFiles.value = []
  try {
    const res = await apiGet<{ files?: LibraryFile[] }>(`/library/items/${encodeURIComponent(w.media_key)}`)
    detailFiles.value = res?.files || []
  } finally {
    loadingDetail.value = false
  }
}

onMounted(loadLibrary)
</script>

<template>
  <AppShell title="媒体库" :badge="total">
    <div class="lib-stats">
      <div class="panel stat-pill">
        <small>电视剧</small>
        <b>{{ summary.tv_count }} 部 · {{ summary.tv_episodes }} 集</b>
      </div>
      <div class="panel stat-pill">
        <small>电影</small>
        <b>{{ summary.movie_count }} 部 · {{ formatBytes(summary.movie_size_bytes) }}</b>
      </div>
      <div class="panel stat-pill">
        <small>动画</small>
        <b>{{ summary.anime_count }} 部 · {{ summary.anime_episodes }} 集</b>
      </div>
      <button
        type="button"
        class="panel stat-pill"
        @click="missingOnly = !missingOnly; page = 1; loadLibrary()"
      >
        <small>有缺集</small>
        <b :class="summary.missing_show_count > 0 ? 'bad' : 'ok'">{{ summary.missing_show_count }} 部</b>
      </button>
    </div>

    <div class="controls-bar">
      <div class="pill-tabs">
        <button
          v-for="t in ['全部', '电视剧', '电影', '动画']"
          :key="t"
          type="button"
          :class="{ on: typeFilter === t }"
          @click="typeFilter = t; page = 1; loadLibrary()"
        >
          {{ t }}
        </button>
      </div>
      <select v-model="resolutionFilter" aria-label="清晰度" @change="page = 1; loadLibrary()">
        <option value="">全部清晰度</option>
        <option value="2160p">2160p</option>
        <option value="1080p">1080p</option>
        <option value="720p">720p</option>
      </select>
      <select v-model="sortBy" aria-label="排序方式" @change="loadLibrary">
        <option value="recent">最近入库</option>
        <option value="missing">缺集最多</option>
        <option value="size">占用体积</option>
        <option value="title">片名排序</option>
      </select>
      <label class="check">
        <input v-model="missingOnly" type="checkbox" @change="page = 1; loadLibrary()" />
        只看缺集
      </label>
      <input
        v-model="keyword"
        type="search"
        placeholder="搜索库内片名…"
        class="end"
        @keyup.enter="page = 1; loadLibrary()"
      />
    </div>

    <div v-if="loading" class="panel empty">正在读取媒体库索引…</div>
    <div v-else-if="items.length === 0" class="panel empty">
      当前筛选条件下暂无已入库作品。可在设置中配置媒体服务器同步或整理本地文件。
    </div>

    <div v-else class="poster-grid-5">
      <article v-for="w in items" :key="w.media_key" class="panel lib-card">
        <button type="button" class="cover-btn" @click="openWorkDrawer(w)">
          <PosterImg :src="w.poster" :alt="w.title" class="wall-poster" />
          <span v-if="w.missing_episodes > 0" class="corner bad">缺 {{ w.missing_episodes }} 集</span>
          <span v-else-if="w.resolutions.length > 0" class="corner">{{ w.resolutions[0] }}</span>
        </button>
        <div class="lib-body">
          <b class="clip" :title="w.title">{{ w.title }}</b>
          <small>
            {{
              w.type === '电影'
                ? [w.size_bytes > 0 ? formatBytes(w.size_bytes) : '', w.year].filter(Boolean).join(' · ') || '已入库'
                : [`已入库 ${w.owned_episodes} 集`, w.year].filter(Boolean).join(' · ')
            }}
          </small>
        </div>
      </article>
    </div>

    <div v-if="total > pageSize" class="between" style="margin-top: 18px">
      <button type="button" class="btn" :disabled="page <= 1" @click="page--; loadLibrary()">上一页</button>
      <span class="sub">第 {{ page }} / {{ totalPages }} 页 · 共 {{ total }} 部</span>
      <button type="button" class="btn" :disabled="page >= totalPages" @click="page++; loadLibrary()">下一页</button>
    </div>

    <AppDialog
      :open="Boolean(selectedWork)"
      :title="selectedWork ? `${selectedWork.title} · 分季与文件` : '详情'"
      wide
      @close="selectedWork = null"
    >
      <template v-if="selectedWork">
        <div class="between wrap" style="margin-bottom: 14px">
          <div class="row wrap" style="gap: 8px">
            <span class="tag">{{ selectedWork.type }}</span>
            <span v-for="r in selectedWork.resolutions" :key="r" class="tag">{{ r }}</span>
            <span v-if="selectedWork.missing_episodes > 0" class="tag bad">
              缺 {{ selectedWork.missing_episodes }} 集
            </span>
          </div>
          <div class="row">
            <button
              v-if="selectedWork.missing_episodes > 0"
              type="button"
              class="mutebtn"
              @click="router.push({ path: '/search', query: { q: selectedWork?.title || '' } }); selectedWork = null"
            >
              搜索补缺集
            </button>
            <button
              type="button"
              class="primary"
              @click="selectedWork && router.push(`/media/${encodeURIComponent(selectedWork.media_key)}`); selectedWork = null"
            >
              打开影片详情
            </button>
          </div>
        </div>

        <div v-if="loadingDetail" class="empty">正在读取本地文件明细…</div>
        <div v-else-if="detailFiles.length === 0" class="empty">
          暂未记录单集文件路径（{{ selectedWork.path || '可在整理记录中查看' }}）。
        </div>
        <div v-else>
          <div v-for="(f, idx) in detailFiles" :key="idx" class="line">
            <div class="grow">
              <b class="clip">
                <template v-if="f.season || f.episode">
                  S{{ String(f.season).padStart(2, '0') }}E{{ String(f.episode).padStart(2, '0') }} ·
                </template>
                {{ f.filename }}
              </b>
              <small class="clip mono">{{ f.path }}</small>
            </div>
            <span v-if="f.resolution" class="tag">{{ f.resolution }}</span>
            <span class="sub">{{ formatBytes(f.size_bytes) }}</span>
          </div>
        </div>
      </template>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.lib-stats {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
  margin-bottom: 16px;
}
.stat-pill {
  padding: 14px 18px;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
}
.lib-card { overflow: hidden; display: flex; flex-direction: column; }
.cover-btn { position: relative; display: block; width: 100%; aspect-ratio: 2 / 3; overflow: hidden; }
.wall-poster { width: 100%; height: 100%; border-radius: 0; }
.corner {
  position: absolute;
  top: 8px;
  left: 8px;
  padding: 2px 8px;
  border-radius: 6px;
  font-size: 11px;
  font-weight: 700;
  background: var(--card);
}
.corner.bad { background: var(--alert); color: var(--bad); }
.lib-body { padding: 10px 12px 12px; }
@media (max-width: 740px) {
  .lib-stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
