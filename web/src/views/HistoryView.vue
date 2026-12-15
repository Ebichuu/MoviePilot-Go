<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppDialog from '@/components/AppDialog.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiDelete, apiGet, apiPost, formatBytes } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface TransferRecord {
  id: number
  src?: string
  dest?: string
  src_storage?: string
  dest_storage?: string
  mode?: string
  type?: string
  category?: string
  title?: string
  year?: string
  tmdbid?: number
  seasons?: string
  episodes?: string
  image?: string
  status: boolean
  errmsg?: string
  date: string
  src_fileitem?: { path?: string; name?: string; size?: number; storage?: string }
}

interface MediaCandidate {
  tmdb_id?: number
  douban_id?: string
  title: string
  year?: string
  type?: string
  poster_path?: string
}

interface PreviewResult {
  source: string
  target: string
  success: boolean
  message?: string
  target_exists?: boolean
  target_size?: number
  target_meta?: string
}

const route = useRoute()
const toast = useToastStore()

const loading = ref(true)
const records = ref<TransferRecord[]>([])
const total = ref(0)
const summary = ref({ today_success: 0, fail: 0, pending: 0 })
const period = ref('')
const stateFilter = ref('')
const keyword = ref('')
const page = ref(1)

// 手动识别弹窗
const identifyTarget = ref<TransferRecord | null>(null)
const mediaQuery = ref('')
const mediaResults = ref<MediaCandidate[]>([])
const pickedMedia = ref<MediaCandidate | null>(null)
const manualTmdbId = ref('')
const manualType = ref('电视剧')
const manualSeason = ref(1)
const targetStorage = ref('local')
const targetPath = ref('')
const transferMode = ref('move')
const overwriteMode = ref('never')
const previewItems = ref<PreviewResult[]>([])
const previewLoading = ref(false)
const executing = ref(false)

const isRemoteStorage = computed(() => targetStorage.value !== 'local' || (identifyTarget.value?.src_storage && identifyTarget.value.src_storage !== 'local'))

const groupedByDate = computed(() => {
  const map = new Map<string, TransferRecord[]>()
  for (const r of records.value) {
    const day = (r.date || '').slice(0, 10) || '未知日期'
    if (!map.has(day)) map.set(day, [])
    map.get(day)!.push(r)
  }
  return Array.from(map.entries())
})

async function loadHistory() {
  loading.value = true
  try {
    const res = await apiGet<{
      list: TransferRecord[]
      total: number
      summary?: { today_success: number; fail: number; pending: number }
    }>('/history/transfer', {
      page: page.value,
      count: 40,
      title: keyword.value.trim() || undefined,
      period: period.value || undefined,
      state: stateFilter.value || undefined,
    })
    records.value = res?.list || []
    total.value = res?.total || 0
    if (res?.summary) {
      summary.value = res.summary
    } else {
      const todayStr = new Date().toISOString().slice(0, 10)
      summary.value = {
        today_success: records.value.filter((r) => r.status && r.date.startsWith(todayStr)).length,
        fail: records.value.filter((r) => !r.status).length,
        pending: records.value.filter((r) => !r.tmdbid).length,
      }
    }
  } finally {
    loading.value = false
  }
}

function openIdentify(rec: TransferRecord) {
  identifyTarget.value = rec
  mediaQuery.value = rec.title || ''
  mediaResults.value = []
  pickedMedia.value = null
  manualTmdbId.value = rec.tmdbid ? String(rec.tmdbid) : ''
  manualType.value = rec.type || '电视剧'
  targetStorage.value = rec.dest_storage || 'local'
  targetPath.value = ''
  transferMode.value = isRemoteStorage.value ? 'move' : 'link'
  overwriteMode.value = 'never'
  previewItems.value = []
}

async function searchMediaCandidates() {
  if (!mediaQuery.value.trim()) return
  try {
    const list = await apiGet<MediaCandidate[]>('/media/search', { title: mediaQuery.value.trim() })
    mediaResults.value = Array.isArray(list) ? list.slice(0, 8) : []
  } catch {
    mediaResults.value = []
  }
}

function pickCandidate(c: MediaCandidate) {
  pickedMedia.value = c
  if (c.tmdb_id) manualTmdbId.value = String(c.tmdb_id)
  if (c.type) manualType.value = c.type
}

async function runPreview() {
  if (!identifyTarget.value) return
  previewLoading.value = true
  try {
    const res = await apiPost<{ items?: PreviewResult[] }>('/transfer/manual', {
      logid: identifyTarget.value.id,
      tmdbid: manualTmdbId.value ? Number(manualTmdbId.value) : undefined,
      type_name: manualType.value,
      season: manualType.value === '电视剧' ? manualSeason.value : undefined,
      target_storage: targetStorage.value,
      target_path: targetPath.value.trim() || undefined,
      transfer_type: transferMode.value,
      overwrite_mode: overwriteMode.value,
      from_history: true,
      preview: true,
    })
    previewItems.value = res?.items || []
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '预览失败')
  } finally {
    previewLoading.value = false
  }
}

async function executeIdentify() {
  if (!identifyTarget.value || executing.value) return
  executing.value = true
  try {
    await apiPost('/transfer/manual', {
      logid: identifyTarget.value.id,
      tmdbid: manualTmdbId.value ? Number(manualTmdbId.value) : undefined,
      type_name: manualType.value,
      season: manualType.value === '电视剧' ? manualSeason.value : undefined,
      target_storage: targetStorage.value,
      target_path: targetPath.value.trim() || undefined,
      transfer_type: transferMode.value,
      overwrite_mode: overwriteMode.value,
      from_history: true,
      preview: false,
    })
    toast.show('已提交手动整理任务')
    identifyTarget.value = null
    await loadHistory()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '整理执行失败')
  } finally {
    executing.value = false
  }
}

async function deleteRecord(rec: TransferRecord) {
  try {
    await apiDelete('/history/transfer', undefined, { body: { id: rec.id } })
    toast.show('已移除记录')
    await loadHistory()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除记录失败')
  }
}

onMounted(() => {
  if (typeof route.query.period === 'string') period.value = route.query.period
  if (typeof route.query.state === 'string') stateFilter.value = route.query.state
  loadHistory()
})
</script>

<template>
  <AppShell title="整理记录" :badge="total">
    <!-- 顶部三项汇总 -->
    <div class="summary-grid">
      <button type="button" class="panel stat-card" @click="period = 'today'; stateFilter = 'success'; loadHistory()">
        <small>今日入库</small>
        <b class="ok">{{ summary.today_success }}</b>
      </button>
      <button type="button" class="panel stat-card" @click="period = ''; stateFilter = 'fail'; loadHistory()">
        <small>整理失败</small>
        <b :class="summary.fail > 0 ? 'bad' : ''">{{ summary.fail }}</b>
      </button>
      <button type="button" class="panel stat-card" @click="period = ''; stateFilter = 'pending'; loadHistory()">
        <small>待识别</small>
        <b :class="summary.pending > 0 ? 'gold' : ''">{{ summary.pending }}</b>
      </button>
    </div>

    <!-- 筛选条 -->
    <div class="controls-bar">
      <div class="pill-tabs">
        <button type="button" :class="{ on: stateFilter === '' }" @click="stateFilter = ''; loadHistory()">全部</button>
        <button type="button" :class="{ on: stateFilter === 'success' }" @click="stateFilter = 'success'; loadHistory()">已入库</button>
        <button type="button" :class="{ on: stateFilter === 'fail' }" @click="stateFilter = 'fail'; loadHistory()">失败</button>
        <button type="button" :class="{ on: stateFilter === 'pending' }" @click="stateFilter = 'pending'; loadHistory()">待识别</button>
      </div>
      <select v-model="period" aria-label="时间范围" @change="loadHistory">
        <option value="">全部时间</option>
        <option value="today">今天</option>
        <option value="yesterday">昨天</option>
        <option value="7d">近 7 天</option>
        <option value="30d">近 30 天</option>
      </select>
      <input
        v-model="keyword"
        type="search"
        placeholder="搜索片名或路径…"
        @keyup.enter="page = 1; loadHistory()"
      />
      <button type="button" class="btn" @click="page = 1; loadHistory()">查询</button>
    </div>

    <div v-if="loading" class="panel empty">正在加载整理记录…</div>
    <div v-else-if="records.length === 0" class="panel empty">没有符合条件的整理记录。</div>

    <div v-else class="col">
      <section v-for="[day, list] in groupedByDate" :key="day" class="panel day-group">
        <div class="day-head">
          <b>{{ day }}</b>
          <span class="tag">{{ list.length }} 条</span>
        </div>

        <div v-for="rec in list" :key="rec.id" class="line rec-row">
          <PosterImg :src="rec.image" :alt="rec.title || '文件'" />
          <div class="grow">
            <b class="clip">
              {{ rec.title || rec.src_fileitem?.name || '未识别文件' }}
              <span v-if="rec.seasons || rec.episodes" class="sub">{{ rec.seasons }} {{ rec.episodes }}</span>
            </b>
            <small class="clip mono">{{ rec.dest || rec.src }}</small>
            <small v-if="!rec.status && rec.errmsg" class="bad">{{ rec.errmsg }}</small>
          </div>

          <span class="tag" :class="rec.status ? 'ok' : 'bad'">
            {{ rec.status ? '已入库' : '失败' }}
          </span>
          <small class="sub">{{ (rec.date || '').slice(11, 16) }}</small>

          <div class="row" style="gap: 6px">
            <button
              type="button"
              :class="!rec.status || !rec.tmdbid ? 'primary' : 'btn'"
              @click="openIdentify(rec)"
            >
              手动识别
            </button>
            <button type="button" class="btn danger" @click="deleteRecord(rec)">删除</button>
          </div>
        </div>
      </section>
    </div>

    <!-- 手动识别与冲突处理弹窗 -->
    <AppDialog
      :open="Boolean(identifyTarget)"
      title="手动识别与整理"
      wide
      @close="identifyTarget = null"
    >
      <div v-if="identifyTarget" class="col">
        <small class="mono">源文件：{{ identifyTarget.src }}</small>

        <div class="row">
          <input
            v-model="mediaQuery"
            type="search"
            class="grow"
            placeholder="输入片名检索 TMDB…"
            @keyup.enter="searchMediaCandidates"
          />
          <button type="button" class="btn" @click="searchMediaCandidates">搜索匹配</button>
        </div>

        <div v-if="mediaResults.length > 0" class="cand-list">
          <button
            v-for="c in mediaResults"
            :key="`${c.tmdb_id}-${c.title}`"
            type="button"
            class="line"
            :class="{ on: pickedMedia?.tmdb_id === c.tmdb_id }"
            @click="pickCandidate(c)"
          >
            <PosterImg :src="c.poster_path" :alt="c.title" />
            <span class="grow">
              <b>{{ c.title }}</b>
              <small>{{ c.year }} · {{ c.type }} · TMDB {{ c.tmdb_id }}</small>
            </span>
          </button>
        </div>

        <div class="row wrap">
          <div class="field grow">
            <label for="id-tmdb">TMDB 编号</label>
            <input id="id-tmdb" v-model="manualTmdbId" placeholder="例如：209867" />
          </div>
          <div class="field grow">
            <label for="id-type">类型</label>
            <select id="id-type" v-model="manualType">
              <option value="电视剧">电视剧</option>
              <option value="电影">电影</option>
            </select>
          </div>
          <div v-if="manualType === '电视剧'" class="field" style="width: 110px">
            <label for="id-season">季号</label>
            <input id="id-season" v-model.number="manualSeason" type="number" min="0" />
          </div>
        </div>

        <div class="row wrap">
          <div class="field grow">
            <label for="id-storage">目标存储源</label>
            <select id="id-storage" v-model="targetStorage">
              <option value="local">本地存储</option>
              <option value="u115">115 网盘</option>
              <option value="alipan">阿里云盘</option>
              <option value="smb">SMB</option>
              <option value="alist">Alist</option>
              <option value="rclone">rclone</option>
            </select>
          </div>
          <div class="field grow">
            <label for="id-mode">整理方式</label>
            <select id="id-mode" v-model="transferMode">
              <option value="move">移动</option>
              <option value="copy">复制</option>
              <option value="link" :disabled="Boolean(isRemoteStorage)">硬链接{{ isRemoteStorage ? '（远程不可用）' : '' }}</option>
              <option value="softlink" :disabled="Boolean(isRemoteStorage)">软链接</option>
            </select>
          </div>
          <div class="field grow">
            <label for="id-conflict">文件冲突时</label>
            <select id="id-conflict" v-model="overwriteMode">
              <option value="never">跳过已有文件</option>
              <option value="size">按体积更大替换</option>
              <option value="always">直接替换</option>
            </select>
          </div>
        </div>

        <div class="field">
          <label for="id-path">目标目录（留空使用分类规则目录）</label>
          <input id="id-path" v-model="targetPath" placeholder="/media/..." />
        </div>

        <div v-if="previewItems.length > 0" class="preview-box">
          <div v-for="(p, idx) in previewItems" :key="idx" class="preview-row">
            <small class="mono">→ {{ p.target || p.message }}</small>
            <small v-if="p.target_exists" class="bad">
              目标已存在（{{ formatBytes(p.target_size) }} {{ p.target_meta || '' }}），将按冲突策略处理
            </small>
          </div>
        </div>

        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" :disabled="previewLoading" @click="runPreview">
            {{ previewLoading ? '正在预览…' : '预览目标路径与冲突' }}
          </button>
          <div class="row">
            <button type="button" class="btn" @click="identifyTarget = null">取消</button>
            <button
              type="button"
              :class="overwriteMode === 'always' ? 'btn danger' : 'primary'"
              :disabled="executing"
              @click="executeIdentify"
            >
              {{ overwriteMode === 'always' ? '确认替换整理' : '开始整理' }}
            </button>
          </div>
        </div>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.summary-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
  margin-bottom: 16px;
}
.stat-card {
  padding: 16px 20px;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
}
.stat-card b { font-size: 24px; }
.day-group { padding: 12px 20px; }
.day-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--line);
}
.rec-row:hover { background: transparent; margin-inline: 0; padding-inline: 0; width: 100%; }
.cand-list {
  max-height: 220px;
  overflow: auto;
  border: 1px solid var(--line);
  border-radius: 12px;
  padding: 0 12px;
}
.preview-box {
  background: var(--raised);
  padding: 12px;
  border-radius: 10px;
}
.preview-row + .preview-row { margin-top: 8px; }
</style>
