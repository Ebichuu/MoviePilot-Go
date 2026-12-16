<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiGet, apiPost, formatBytes, getToken } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface SearchTorrent {
  title: string
  description?: string
  site: number
  site_name: string
  enclosure: string
  size: number
  seeders: number
  peers: number
  volume_factor?: string
  page_url?: string
  pubdate?: string
}

interface SearchResultItem {
  meta_info?: {
    name?: string
    title?: string
    year?: string
    season_episode?: string
    resource_pix?: string
    resource_type?: string
    video_encode?: string
    resource_team?: string
  }
  media_info?: {
    title?: string
    year?: string
    type?: string
    tmdb_id?: number
    poster_path?: string
  }
  torrent_info: SearchTorrent
  rule_match?: boolean
  rule_reason?: string
}

interface SiteProgress {
  site_id?: number
  site: string
  status: string
  status_label?: string
  message?: string
  count?: number
}

const route = useRoute()
const router = useRouter()
const toast = useToastStore()

const query = ref('')
const searching = ref(false)
const results = ref<SearchResultItem[]>([])
const siteStatuses = ref<SiteProgress[]>([])
const resolutionFilter = ref('')
const siteFilter = ref('')
const onlyMatched = ref(false)
const downloadingKey = ref('')

let currentES: EventSource | null = null

const groupedByWork = computed(() => {
  const map = new Map<string, { title: string; year: string; poster: string; tmdbid?: number; items: SearchResultItem[] }>()
  for (const item of results.value) {
    const t = item.torrent_info
    const meta = item.meta_info || {}
    const media = item.media_info || {}
    if (resolutionFilter.value && (meta.resource_pix || '').toLowerCase() !== resolutionFilter.value.toLowerCase()) {
      continue
    }
    if (siteFilter.value && t.site_name !== siteFilter.value) {
      continue
    }
    if (onlyMatched.value && item.rule_match === false) {
      continue
    }
    const workTitle = media.title || meta.title || meta.name || '未分组资源'
    const key = media.tmdb_id ? `tmdb:${media.tmdb_id}` : workTitle
    if (!map.has(key)) {
      map.set(key, {
        title: workTitle,
        year: media.year || meta.year || '',
        poster: media.poster_path || '',
        tmdbid: media.tmdb_id,
        items: [],
      })
    }
    map.get(key)!.items.push(item)
  }
  return Array.from(map.values())
})

const siteNames = computed(() => {
  const set = new Set<string>()
  for (const r of results.value) {
    if (r.torrent_info?.site_name) set.add(r.torrent_info.site_name)
  }
  return Array.from(set)
})

const timeoutSites = computed(() =>
  siteStatuses.value.filter((s) => /timeout|error|fail|超时|失败/i.test(`${s.status} ${s.status_label || ''}`)),
)

function stopStream() {
  if (currentES) {
    currentES.close()
    currentES = null
  }
}

async function runSearch() {
  const kw = query.value.trim()
  if (!kw) return
  stopStream()
  searching.value = true
  results.value = []
  siteStatuses.value = []
  router.replace({ query: { q: kw } })

  const token = getToken()
  const sp = new URLSearchParams({ keyword: kw })
  if (token) sp.set('token', token)

  try {
    const seenKeys = new Set<string>()
    const appendItems = (batch: SearchResultItem[], siteNameHint?: string) => {
      let added = 0
      for (const item of batch) {
        if (!item?.torrent_info) continue
        const key = `${item.torrent_info.site || item.torrent_info.site_name || ''}|${item.torrent_info.enclosure || item.torrent_info.title}`
        if (seenKeys.has(key)) continue
        seenKeys.add(key)
        results.value.push(item)
        added++
      }
      if (siteNameHint && added > 0) {
        const idx = siteStatuses.value.findIndex((s) => s.site === siteNameHint)
        if (idx >= 0) {
          siteStatuses.value[idx].count = (siteStatuses.value[idx].count || 0) + added
        }
      }
    }

    const es = new EventSource(`/api/v1/search/title/stream?${sp.toString()}`)
    currentES = es
    es.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data)
        let siteNameHint = ''
        if (msg?.type === 'site_status' || msg?.site) {
          siteNameHint = msg.site || msg.site_name || `站点 ${msg.site_id || ''}`
          const idx = siteStatuses.value.findIndex((s) => s.site === siteNameHint)
          const prevCount = idx >= 0 ? siteStatuses.value[idx].count || 0 : 0
          const entry: SiteProgress = {
            site_id: msg.site_id,
            site: siteNameHint,
            status: msg.status || 'ok',
            status_label: msg.status_label,
            message: msg.message,
            count: typeof msg.count === 'number' ? msg.count : prevCount,
          }
          if (idx >= 0) siteStatuses.value[idx] = entry
          else siteStatuses.value.push(entry)
        }
        if (Array.isArray(msg?.items) && msg.items.length > 0) {
          appendItems(msg.items, siteNameHint)
        } else if (Array.isArray(msg?.results)) {
          appendItems(msg.results, siteNameHint)
        } else if (Array.isArray(msg?.data)) {
          appendItems(msg.data, siteNameHint)
        } else if (msg?.torrent_info) {
          appendItems([msg], siteNameHint)
        }
        if (Array.isArray(msg?.site_statuses)) {
          for (const st of msg.site_statuses as SiteProgress[]) {
            if (!st?.site) continue
            const idx = siteStatuses.value.findIndex((s) => s.site === st.site)
            if (idx >= 0) {
              siteStatuses.value[idx] = { ...siteStatuses.value[idx], ...st }
            } else {
              siteStatuses.value.push(st)
            }
          }
        }
        if (msg?.type === 'error') {
          if (msg.message) toast.show(String(msg.message))
          searching.value = false
          stopStream()
          return
        }
        if (msg?.done || msg?.type === 'done' || msg?.type === 'complete') {
          searching.value = false
          stopStream()
          evaluateRuleHints()
        }
      } catch {
        // ignore heartbeat
      }
    }
    es.onerror = async () => {
      stopStream()
      if (results.value.length === 0) {
        // 降级调用同步搜索接口
        try {
          const fallback = await apiGet<SearchResultItem[]>('/search/title', { keyword: kw })
          if (Array.isArray(fallback)) results.value = fallback
          evaluateRuleHints()
        } catch (err) {
          toast.show(err instanceof Error ? err.message : '搜索失败')
        }
      }
      searching.value = false
    }
  } catch {
    searching.value = false
  }
}

async function evaluateRuleHints() {
  if (results.value.length === 0) return
  try {
    const candidates = results.value.slice(0, 60).map((r) => ({
      title: r.torrent_info.title,
      site: r.torrent_info.site_name,
      size_bytes: r.torrent_info.size,
      seeders: r.torrent_info.seeders,
      promo: r.torrent_info.volume_factor || '',
    }))
    const batch = await apiPost<{ results?: Array<{ matched: boolean; reason?: string }> }>(
      '/system/ruletest/batch',
      { candidates },
    )
    if (Array.isArray(batch?.results)) {
      batch.results.forEach((res, idx) => {
        if (results.value[idx]) {
          results.value[idx].rule_match = res.matched
          results.value[idx].rule_reason = res.reason || ''
        }
      })
    }
  } catch {
    // optional rule hint enrichment
  }
}

async function startDownload(item: SearchResultItem) {
  const key = item.torrent_info.enclosure || item.torrent_info.title
  downloadingKey.value = key
  try {
    await apiPost('/download', {
      torrent_in: item.torrent_info,
      media_in: item.media_info || {},
    })
    toast.show(`已推送下载：${item.torrent_info.title.slice(0, 32)}`)
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '推送下载失败')
  } finally {
    downloadingKey.value = ''
  }
}

onMounted(async () => {
  const q = typeof route.query.q === 'string' ? route.query.q : ''
  if (q) {
    query.value = q
    runSearch()
  } else {
    try {
      const last = await apiGet<SearchResultItem[]>('/search/last')
      if (Array.isArray(last) && last.length > 0) results.value = last
    } catch {
      // no last search
    }
  }
})

onBeforeUnmount(stopStream)
</script>

<template>
  <AppShell title="搜索" :badge="results.length || undefined">
    <form class="panel search-box row" @submit.prevent="runSearch">
      <AppIcon name="search" />
      <input
        id="search-input"
        v-model="query"
        type="search"
        class="grow"
        placeholder="输入片名、季集（如 沙丘 / 芙莉莲 S02E10）回车搜索各站点资源…"
      />
      <button type="submit" class="primary" :disabled="searching">
        {{ searching ? '搜索中…' : '搜索' }}
      </button>
    </form>

    <!-- 站点响应状态与超时提示 -->
    <div v-if="siteStatuses.length > 0" class="row wrap site-bar">
      <span
        v-for="s in siteStatuses"
        :key="s.site"
        class="tag"
        :class="/timeout|error|fail|超时|失败/i.test(s.status + (s.status_label || '')) ? 'bad' : 'ok'"
      >
        {{ s.site }} · {{ s.status_label || s.status }}
        <template v-if="s.count !== undefined"> ({{ s.count }})</template>
      </span>
      <span v-if="timeoutSites.length > 0" class="sub">
        {{ timeoutSites.length }} 个站点超时已跳过
      </span>
    </div>

    <!-- 筛选条 -->
    <div v-if="results.length > 0" class="controls-bar" style="margin-top: 14px">
      <select v-model="resolutionFilter" aria-label="清晰度筛选">
        <option value="">全部清晰度</option>
        <option value="2160p">2160p</option>
        <option value="1080p">1080p</option>
        <option value="720p">720p</option>
      </select>
      <select v-model="siteFilter" aria-label="站点筛选">
        <option value="">全部站点</option>
        <option v-for="sn in siteNames" :key="sn" :value="sn">{{ sn }}</option>
      </select>
      <label class="check">
        <input v-model="onlyMatched" type="checkbox" />
        仅看符合过滤规则
      </label>
    </div>

    <div v-if="searching && results.length === 0" class="panel empty">
      正在并发检索已启用站点，请稍候…
    </div>
    <div v-else-if="results.length === 0" class="panel empty">
      输入片名开始全站聚合搜索，结果按作品自动归类并标注规则命中原因。
    </div>

    <div v-else class="col">
      <section v-for="grp in groupedByWork" :key="grp.title" class="panel work-group">
        <div class="between work-head">
          <div class="row">
            <PosterImg v-if="grp.poster" :src="grp.poster" :alt="grp.title" />
            <div>
              <h3>
                {{ grp.title }}
                <span v-if="grp.year" class="sub">({{ grp.year }})</span>
              </h3>
              <small>{{ grp.items.length }} 条匹配资源</small>
            </div>
          </div>
          <router-link
            v-if="grp.tmdbid"
            :to="`/media/${encodeURIComponent('tmdb:' + grp.tmdbid)}`"
            class="link"
          >
            影片详情 <AppIcon name="right" />
          </router-link>
        </div>

        <div v-for="(item, idx) in grp.items" :key="idx" class="line torrent-row">
          <div class="grow">
            <b class="clip">{{ item.torrent_info.title }}</b>
            <small class="clip">{{ item.torrent_info.description || item.torrent_info.pubdate }}</small>
            <div class="row wrap" style="margin-top: 6px; gap: 6px">
              <span class="tag">{{ item.torrent_info.site_name }}</span>
              <span v-if="item.meta_info?.resource_pix" class="tag">{{ item.meta_info.resource_pix }}</span>
              <span v-if="item.meta_info?.resource_type" class="tag">{{ item.meta_info.resource_type }}</span>
              <span v-if="item.torrent_info.volume_factor" class="tag ok">{{ item.torrent_info.volume_factor }}</span>
              <span class="tag">{{ formatBytes(item.torrent_info.size) }}</span>
              <span class="tag">↑ {{ item.torrent_info.seeders }}</span>
              <span v-if="item.rule_match === true" class="tag ok">符合规则</span>
              <span v-else-if="item.rule_match === false" class="tag bad">
                不符合 · {{ item.rule_reason || '未命中优先级规则' }}
              </span>
            </div>
          </div>
          <button
            type="button"
            class="primary"
            :disabled="downloadingKey === (item.torrent_info.enclosure || item.torrent_info.title)"
            @click="startDownload(item)"
          >
            <AppIcon name="down" />
            下载
          </button>
        </div>
      </section>
    </div>
  </AppShell>
</template>

<style scoped>
.search-box {
  padding: 10px 14px;
  margin-bottom: 14px;
}
.search-box input {
  background: transparent;
  padding: 6px 8px;
}
.site-bar {
  gap: 8px;
  margin-bottom: 12px;
}
.work-group { padding: 14px 20px; }
.work-head {
  padding-bottom: 12px;
  border-bottom: 1px solid var(--line);
}
.torrent-row:hover { background: transparent; margin-inline: 0; padding-inline: 0; width: 100%; }
</style>
