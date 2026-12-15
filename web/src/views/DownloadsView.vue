<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiDelete, apiGet, apiPost, formatBytes } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface DownloadTask {
  hash: string
  downloader: string
  title: string
  name?: string
  site_name?: string
  season_episode?: string
  size: number
  progress: number
  state: string
  bucket?: 'downloading' | 'waiting' | 'seeding' | 'error'
  error_message?: string
  dlspeed?: string
  upspeed?: string
  left_time?: string
  save_path?: string
  tags?: string
}

interface DownloadClient {
  name: string
  type?: string
}

const route = useRoute()
const toast = useToastStore()

const loading = ref(true)
const tasks = ref<DownloadTask[]>([])
const clients = ref<DownloadClient[]>([])
const selectedClient = ref('')
const activeGroup = ref<'all' | 'error' | 'downloading' | 'waiting' | 'seeding'>('all')

const addOpen = ref(false)
const addTab = ref<'magnet' | 'torrent'>('magnet')
const magnetInput = ref('')
const torrentFile = ref<File | null>(null)
const addDownloader = ref('')
const addSavePath = ref('')
const addTags = ref('')
const addPaused = ref(false)
const adding = ref(false)

const deleteTarget = ref<DownloadTask | null>(null)
const deleteFiles = ref(false)

let timer: ReturnType<typeof setInterval> | null = null

function resolveBucket(t: DownloadTask): 'error' | 'downloading' | 'waiting' | 'seeding' {
  if (t.bucket) return t.bucket
  const s = (t.state || '').toLowerCase()
  if (s.includes('error') || s.includes('fail') || s.includes('missing')) return 'error'
  if (s.includes('seed') || s.includes('upload') || t.progress >= 100) return 'seeding'
  if (s.includes('pause') || s.includes('stop') || s.includes('wait') || s.includes('queue')) return 'waiting'
  return 'downloading'
}

const grouped = computed(() => {
  const buckets = {
    error: [] as DownloadTask[],
    downloading: [] as DownloadTask[],
    waiting: [] as DownloadTask[],
    seeding: [] as DownloadTask[],
  }
  for (const t of tasks.value) {
    buckets[resolveBucket(t)].push(t)
  }
  return buckets
})

const sections = computed(() => {
  const all = [
    { key: 'error' as const, label: '出错', cls: 'bad', items: grouped.value.error },
    { key: 'downloading' as const, label: '正在下载', cls: 'blue', items: grouped.value.downloading },
    { key: 'waiting' as const, label: '等待中', cls: 'sub', items: grouped.value.waiting },
    { key: 'seeding' as const, label: '做种中', cls: 'ok', items: grouped.value.seeding },
  ]
  if (activeGroup.value === 'all') return all.filter((s) => s.items.length > 0)
  return all.filter((s) => s.key === activeGroup.value)
})

async function loadDownloads() {
  try {
    const list = await apiGet<DownloadTask[]>('/download', {
      name: selectedClient.value || undefined,
      include_all: true,
    })
    tasks.value = Array.isArray(list) ? list : []
  } finally {
    loading.value = false
  }
}

async function loadClients() {
  try {
    const list = await apiGet<DownloadClient[]>('/download/clients')
    clients.value = Array.isArray(list) ? list : []
    if (!addDownloader.value && clients.value[0]) {
      addDownloader.value = clients.value[0].name
    }
  } catch {
    clients.value = []
  }
}

async function controlTask(t: DownloadTask, action: 'start' | 'stop') {
  try {
    await apiGet(`/download/${action}/${t.hash}`, { name: t.downloader })
    toast.show(action === 'start' ? '已恢复下载' : '已暂停下载')
    await loadDownloads()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '控制失败')
  }
}

function openDelete(t: DownloadTask) {
  deleteTarget.value = t
  deleteFiles.value = false
}

async function confirmDelete() {
  if (!deleteTarget.value) return
  try {
    await apiDelete(`/download/${deleteTarget.value.hash}`, {
      name: deleteTarget.value.downloader,
      delete_files: deleteFiles.value,
    })
    toast.show(deleteFiles.value ? '已删除任务及本地文件' : '已移除下载任务（保留本地文件）')
    deleteTarget.value = null
    await loadDownloads()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除失败')
  }
}

function onFileSelect(e: Event) {
  const input = e.target as HTMLInputElement
  torrentFile.value = input.files?.[0] || null
}

async function submitManualAdd() {
  if (adding.value) return
  adding.value = true
  try {
    if (addTab.value === 'magnet') {
      if (!magnetInput.value.trim().toLowerCase().startsWith('magnet:?')) {
        toast.show('请输入 magnet:? 开头的有效磁力链接')
        return
      }
      await apiPost('/download/manual', {
        magnet: magnetInput.value.trim(),
        downloader: addDownloader.value,
        save_path: addSavePath.value.trim(),
        tags: addTags.value
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean),
        paused: addPaused.value,
      })
    } else {
      if (!torrentFile.value) {
        toast.show('请选择一个 .torrent 种子文件')
        return
      }
      const fd = new FormData()
      fd.append('file', torrentFile.value)
      fd.append('downloader', addDownloader.value)
      fd.append('save_path', addSavePath.value.trim())
      fd.append('tags', addTags.value.trim())
      fd.append('paused', String(addPaused.value))
      await apiPost('/download/manual', fd)
    }
    toast.show('已提交下载任务')
    addOpen.value = false
    magnetInput.value = ''
    torrentFile.value = null
    await loadDownloads()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '添加下载失败')
  } finally {
    adding.value = false
  }
}

onMounted(async () => {
  const grp = String(route.query.group || '')
  if (grp === 'error' || grp === 'errors') activeGroup.value = 'error'
  await Promise.all([loadClients(), loadDownloads()])
  timer = setInterval(loadDownloads, 8000)
})

onBeforeUnmount(() => {
  if (timer) clearInterval(timer)
})
</script>

<template>
  <AppShell title="下载" :badge="tasks.length">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button type="button" :class="{ on: activeGroup === 'all' }" @click="activeGroup = 'all'">
          全部 {{ tasks.length }}
        </button>
        <button
          type="button"
          :class="{ on: activeGroup === 'error' }"
          @click="activeGroup = 'error'"
        >
          出错 <span v-if="grouped.error.length" class="bad">{{ grouped.error.length }}</span>
        </button>
        <button
          type="button"
          :class="{ on: activeGroup === 'downloading' }"
          @click="activeGroup = 'downloading'"
        >
          正在下载 {{ grouped.downloading.length }}
        </button>
        <button type="button" :class="{ on: activeGroup === 'waiting' }" @click="activeGroup = 'waiting'">
          等待中 {{ grouped.waiting.length }}
        </button>
        <button type="button" :class="{ on: activeGroup === 'seeding' }" @click="activeGroup = 'seeding'">
          做种中 {{ grouped.seeding.length }}
        </button>
      </div>

      <select v-if="clients.length > 1" v-model="selectedClient" aria-label="下载器" @change="loadDownloads">
        <option value="">全部下载器</option>
        <option v-for="c in clients" :key="c.name" :value="c.name">{{ c.name }}</option>
      </select>

      <div class="end row">
        <button type="button" class="btn" @click="loadDownloads">
          <AppIcon name="refresh" />
          刷新
        </button>
        <button type="button" class="primary" @click="addOpen = true">
          <AppIcon name="plus" />
          添加下载
        </button>
      </div>
    </div>

    <div v-if="loading" class="panel empty">正在查询下载队列…</div>
    <div v-else-if="sections.length === 0" class="panel empty">
      当前分组下没有下载任务。
    </div>

    <div v-else class="col">
      <section v-for="sec in sections" :key="sec.key" class="panel dl-group">
        <div class="title group-title">
          <h2>
            {{ sec.label }}
            <span class="tag" :class="sec.cls">{{ sec.items.length }}</span>
          </h2>
        </div>

        <div v-for="t in sec.items" :key="t.hash" class="line dl-row">
          <div class="grow">
            <b class="clip">{{ t.name || t.title }} <span v-if="t.season_episode" class="sub">{{ t.season_episode }}</span></b>
            <small class="clip">
              {{ formatBytes(t.size) }}
              <template v-if="t.dlspeed && t.dlspeed !== '0.0B'"> · ↓ {{ t.dlspeed }}/s</template>
              <template v-if="t.upspeed && t.upspeed !== '0.0B'"> · ↑ {{ t.upspeed }}/s</template>
              <template v-if="t.left_time"> · 剩 {{ t.left_time }}</template>
              · {{ t.downloader }}
              <template v-if="t.site_name"> · {{ t.site_name }}</template>
            </small>
            <small v-if="t.error_message" class="bad">{{ t.error_message }}</small>
          </div>

          <!-- 严守规范：下载仅显示百分比与速度，绝不放进度条 -->
          <span class="pct" :class="sec.key === 'error' ? 'bad' : sec.key === 'seeding' ? 'ok' : 'blue'">
            {{ Math.round(t.progress) }}<span>%</span>
          </span>

          <div class="row" style="gap: 6px">
            <button
              v-if="sec.key === 'waiting' || sec.key === 'error'"
              type="button"
              class="btn"
              @click="controlTask(t, 'start')"
            >
              继续
            </button>
            <button
              v-else-if="sec.key === 'downloading'"
              type="button"
              class="btn"
              @click="controlTask(t, 'stop')"
            >
              暂停
            </button>
            <button type="button" class="btn danger" @click="openDelete(t)">删除</button>
          </div>
        </div>
      </section>
    </div>

    <!-- 添加下载弹窗（磁力链接 / 上传种子文件） -->
    <AppDialog :open="addOpen" title="添加下载" @close="addOpen = false">
      <div class="pill-tabs" style="margin-bottom: 14px">
        <button type="button" :class="{ on: addTab === 'magnet' }" @click="addTab = 'magnet'">磁力链接</button>
        <button type="button" :class="{ on: addTab === 'torrent' }" @click="addTab = 'torrent'">种子文件 (.torrent)</button>
      </div>
      <form class="col" @submit.prevent="submitManualAdd">
        <div v-if="addTab === 'magnet'" class="field">
          <label for="dl-magnet">磁力链接</label>
          <textarea
            id="dl-magnet"
            v-model="magnetInput"
            rows="3"
            placeholder="magnet:?xt=urn:btih:..."
          ></textarea>
        </div>
        <div v-else class="field">
          <label for="dl-file">选择 .torrent 文件</label>
          <input id="dl-file" type="file" accept=".torrent" @change="onFileSelect" />
        </div>

        <div class="row">
          <div class="field grow">
            <label for="dl-client">下载器</label>
            <select id="dl-client" v-model="addDownloader">
              <option value="">默认下载器</option>
              <option v-for="c in clients" :key="c.name" :value="c.name">{{ c.name }}</option>
            </select>
          </div>
          <div class="field grow">
            <label for="dl-tags">标签（逗号分隔）</label>
            <input id="dl-tags" v-model="addTags" placeholder="MOVIEPILOT,手动" />
          </div>
        </div>

        <div class="field">
          <label for="dl-path">保存目录（留空使用下载器默认目录）</label>
          <input id="dl-path" v-model="addSavePath" placeholder="/downloads/..." />
        </div>

        <label class="check">
          <input v-model="addPaused" type="checkbox" />
          添加后保持暂停状态
        </label>

        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="addOpen = false">取消</button>
          <button type="submit" class="primary" :disabled="adding">
            {{ adding ? '正在提交…' : '开始下载' }}
          </button>
        </div>
      </form>
    </AppDialog>

    <!-- 删除任务确认弹窗（可选是否同时删除本地文件） -->
    <AppDialog :open="Boolean(deleteTarget)" title="删除下载任务" @close="deleteTarget = null">
      <p style="margin-bottom: 12px; color: var(--sub)">
        确定移除任务 <b style="color: var(--text)">{{ deleteTarget?.title }}</b>？
      </p>
      <label class="check" style="margin-bottom: 18px">
        <input v-model="deleteFiles" type="checkbox" />
        同时删除磁盘上的已下载文件（不可恢复）
      </label>
      <div class="between">
        <button type="button" class="btn" @click="deleteTarget = null">取消</button>
        <button type="button" class="btn danger" @click="confirmDelete">
          {{ deleteFiles ? '删除任务和文件' : '仅移除任务' }}
        </button>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.dl-group { padding: 0 22px 10px; }
.group-title { height: 52px; border-bottom: 1px solid var(--line); }
.group-title h2 { display: flex; align-items: center; gap: 10px; font-size: 16px; }
.dl-row:hover { background: transparent; margin-inline: 0; padding-inline: 0; width: 100%; }
</style>
