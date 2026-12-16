<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiGet, apiPost, formatBytes } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface SiteResource {
  title: string
  description?: string
  site: number
  site_name?: string
  enclosure: string
  page_url?: string
  size: number
  seeders: number
  peers: number
  volume_factor?: string
  pubdate?: string
  library_hit?: string
}

interface SiteCategory {
  id: string
  desc: string
}

const route = useRoute()
const router = useRouter()
const toast = useToastStore()

const siteId = Number(route.params.siteId)
const siteName = ref(`站点 #${siteId}`)
const loading = ref(true)
const resources = ref<SiteResource[]>([])
const categories = ref<SiteCategory[]>([])
const selectedCat = ref('')
const keyword = ref('')
const page = ref(1)

const detailTarget = ref<SiteResource | null>(null)
const detailFiles = ref<Array<{ path: string; size_bytes: number }>>([])
const downloadTarget = ref<SiteResource | null>(null)
const dlTags = ref('')
const dlSavePath = ref('')

async function loadMeta() {
  try {
    const [site, cats] = await Promise.allSettled([
      apiGet<{ name?: string }>(`/site/${siteId}`),
      apiGet<SiteCategory[]>(`/site/category/${siteId}`),
    ])
    if (site.status === 'fulfilled' && site.value?.name) siteName.value = site.value.name
    if (cats.status === 'fulfilled' && Array.isArray(cats.value)) categories.value = cats.value
  } catch {
    // ignore
  }
}

async function loadResources() {
  loading.value = true
  try {
    const list = await apiGet<SiteResource[]>(`/site/resource/${siteId}`, {
      keyword: keyword.value.trim() || undefined,
      cat: selectedCat.value || undefined,
      page: page.value,
      recognize: true,
    })
    resources.value = Array.isArray(list) ? list : []
  } catch {
    resources.value = []
  } finally {
    loading.value = false
  }
}

function extractResourceId(enclosure: string, fallback: string): string {
  const s = (enclosure || '').trim()
  const marker = `/api/v1/resource/download/${siteId}/`
  if (s.includes(marker)) {
    return decodeURIComponent(s.slice(s.indexOf(marker) + marker.length))
  }
  return s || fallback
}

async function openDetails(r: SiteResource) {
  detailTarget.value = r
  detailFiles.value = []
  try {
    const loc = extractResourceId(r.enclosure, r.title)
    const res = await apiGet<{ files?: Array<{ path: string; size_bytes: number }> }>(
      `/resource/files/${siteId}/${encodeURIComponent(loc)}`,
    )
    detailFiles.value = res?.files || []
  } catch {
    detailFiles.value = []
  }
}

async function confirmDownload() {
  if (!downloadTarget.value) return
  try {
    await apiPost('/download', {
      torrent_in: { ...downloadTarget.value, site: siteId },
      save_path: dlSavePath.value.trim() || undefined,
      tags: dlTags.value
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean),
    })
    toast.show('已提交下载任务')
    downloadTarget.value = null
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '推送下载失败')
  }
}

onMounted(async () => {
  await loadMeta()
  await loadResources()
})
</script>

<template>
  <AppShell :title="`${siteName} · 站点资源`">
    <div class="controls-bar">
      <button type="button" class="btn" @click="router.push('/sites')">
        <AppIcon name="left" />
        返回站点
      </button>
      <select v-if="categories.length > 0" v-model="selectedCat" aria-label="站点分类" @change="page = 1; loadResources()">
        <option value="">全部分类</option>
        <option v-for="c in categories" :key="c.id" :value="c.id">{{ c.desc }}</option>
      </select>
      <input
        v-model="keyword"
        type="search"
        placeholder="在当前站点内搜索种子…"
        class="grow"
        @keyup.enter="page = 1; loadResources()"
      />
      <button type="button" class="primary" @click="page = 1; loadResources()">查询</button>
    </div>

    <div v-if="loading" class="panel empty">正在拉取站点种子列表…</div>
    <div v-else-if="resources.length === 0" class="panel empty">当前站点没有匹配的种子资源。</div>

    <section v-else class="panel list-box">
      <div v-for="(r, idx) in resources" :key="idx" class="line res-row">
        <div class="grow">
          <b class="clip">{{ r.title }}</b>
          <small class="clip">{{ r.description || r.pubdate }}</small>
          <div class="row wrap" style="margin-top: 6px; gap: 6px">
            <span class="tag">{{ formatBytes(r.size) }}</span>
            <span class="tag">↑ {{ r.seeders }} / ↓ {{ r.peers }}</span>
            <span v-if="r.volume_factor" class="tag ok">{{ r.volume_factor }}</span>
            <span v-if="r.library_hit" class="tag gold">{{ r.library_hit }}</span>
          </div>
        </div>
        <div class="row" style="gap: 6px">
          <button type="button" class="btn" @click="openDetails(r)">详情</button>
          <button type="button" class="primary" @click="downloadTarget = r">下载</button>
        </div>
      </div>

      <div class="between" style="padding-top: 14px">
        <button type="button" class="btn" :disabled="page <= 1" @click="page--; loadResources()">上一页</button>
        <span class="sub">第 {{ page }} 页</span>
        <button type="button" class="btn" @click="page++; loadResources()">下一页</button>
      </div>
    </section>

    <AppDialog :open="Boolean(detailTarget)" title="种子详情" @close="detailTarget = null">
      <template v-if="detailTarget">
        <b style="display: block; margin-bottom: 10px">{{ detailTarget.title }}</b>
        <dl>
          <dt>体积</dt>
          <dd>{{ formatBytes(detailTarget.size) }}</dd>
          <dt>做种 / 下载</dt>
          <dd>{{ detailTarget.seeders }} / {{ detailTarget.peers }}</dd>
          <dt>促销</dt>
          <dd>{{ detailTarget.volume_factor || '普通' }}</dd>
          <dt>发布时间</dt>
          <dd>{{ detailTarget.pubdate || '未知' }}</dd>
        </dl>
        <div v-if="detailFiles.length > 0">
          <h3 style="margin: 12px 0 6px">包含文件 ({{ detailFiles.length }})</h3>
          <div v-for="(f, i) in detailFiles" :key="i" class="between" style="padding: 4px 0">
            <small class="mono clip">{{ f.path }}</small>
            <small>{{ formatBytes(f.size_bytes) }}</small>
          </div>
        </div>
        <div class="between" style="margin-top: 14px">
          <button type="button" class="btn" @click="detailTarget = null">关闭</button>
          <button
            type="button"
            class="primary"
            @click="downloadTarget = detailTarget; detailTarget = null"
          >
            立即下载
          </button>
        </div>
      </template>
    </AppDialog>

    <AppDialog :open="Boolean(downloadTarget)" title="推送下载" @close="downloadTarget = null">
      <form class="col" @submit.prevent="confirmDownload">
        <small>{{ downloadTarget?.title }}</small>
        <div class="field">
          <label for="sr-path">保存目录（留空走默认目录）</label>
          <input id="sr-path" v-model="dlSavePath" placeholder="/downloads/..." />
        </div>
        <div class="field">
          <label for="sr-tags">标签（逗号分隔）</label>
          <input id="sr-tags" v-model="dlTags" placeholder="MOVIEPILOT" />
        </div>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="downloadTarget = null">取消</button>
          <button type="submit" class="primary">确认下载</button>
        </div>
      </form>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.list-box { padding: 14px 20px; }
.res-row:hover { background: transparent; margin-inline: 0; padding-inline: 0; width: 100%; }
</style>
