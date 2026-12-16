<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiPost, formatBytes } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface StorageFile {
  storage: string
  type: 'dir' | 'file'
  name: string
  path: string
  extension?: string
  size: number
  has_nfo?: boolean
  recognized_title?: string
  season_episode?: string
  resolution?: string
}

const toast = useToastStore()

const roots = [
  { id: 'local', label: '本地存储' },
  { id: 'u115', label: '115 网盘' },
  { id: 'alipan', label: '阿里云盘' },
  { id: 'smb', label: 'SMB' },
  { id: 'alist', label: 'Alist' },
  { id: 'rclone', label: 'rclone' },
]

const currentStorage = ref('local')
const currentPath = ref('/')
const keyword = ref('')
const loading = ref(true)
const items = ref<StorageFile[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 50
const totalPages = computed(() => Math.max(1, Math.ceil(total.value / pageSize)))
const selectedPaths = ref<string[]>([])

// 手动整理弹窗
const orgOpen = ref(false)
const orgTargets = ref<StorageFile[]>([])
const orgTargetStorage = ref('local')
const orgTargetPath = ref('')
const orgMode = ref('move')
const orgOverwrite = ref('never')

// 删除确认弹窗
const delOpen = ref(false)

const isRemote = computed(() => currentStorage.value !== 'local' || orgTargetStorage.value !== 'local')

const breadcrumbs = computed(() => {
  const parts = currentPath.value.split('/').filter(Boolean)
  const out = [{ label: '根目录', path: '/' }]
  let acc = ''
  for (const p of parts) {
    acc += '/' + p
    out.push({ label: p, path: acc })
  }
  return out
})

async function loadFiles() {
  loading.value = true
  selectedPaths.value = []
  try {
    const res = await apiPost<{ items?: StorageFile[]; total?: number }>('/storage/list_enriched', {
      storage: currentStorage.value,
      path: currentPath.value,
      keyword: keyword.value.trim(),
      page: page.value,
      count: pageSize,
    })
    items.value = res?.items || []
    total.value = typeof res?.total === 'number' ? res.total : items.value.length
  } catch {
    items.value = []
    total.value = 0
  } finally {
    loading.value = false
  }
}

function enterFolder(f: StorageFile) {
  if (f.type !== 'dir') return
  currentPath.value = f.path || (currentPath.value.replace(/\/+$/, '') + '/' + f.name)
  page.value = 1
  loadFiles()
}

function switchStorage(id: string) {
  currentStorage.value = id
  currentPath.value = '/'
  page.value = 1
  loadFiles()
}

function toggleSelect(path: string) {
  const idx = selectedPaths.value.indexOf(path)
  if (idx >= 0) selectedPaths.value.splice(idx, 1)
  else selectedPaths.value.push(path)
}

function openOrganize(files: StorageFile[]) {
  orgTargets.value = files
  orgTargetStorage.value = currentStorage.value
  orgMode.value = currentStorage.value === 'local' ? 'link' : 'move'
  orgOverwrite.value = 'never'
  orgOpen.value = true
}

async function submitOrganize() {
  try {
    await apiPost('/transfer/manual', {
      fileitems: orgTargets.value.map((f) => ({
        storage: f.storage || currentStorage.value,
        type: f.type,
        name: f.name,
        path: f.path,
        size: f.size,
      })),
      target_storage: orgTargetStorage.value,
      target_path: orgTargetPath.value.trim() || undefined,
      transfer_type: orgMode.value,
      overwrite_mode: orgOverwrite.value,
      preview: false,
    })
    toast.show(`已提交 ${orgTargets.value.length} 项整理任务`)
    orgOpen.value = false
    await loadFiles()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '整理失败')
  }
}

async function scrapeSelected() {
  const chosen = items.value.filter((f) => selectedPaths.value.includes(f.path))
  if (chosen.length === 0) return
  try {
    for (const f of chosen) {
      await apiPost(`/media/scrape/${currentStorage.value}`, {
        storage: currentStorage.value,
        path: f.path,
        name: f.name,
        type: f.type,
      })
    }
    toast.show(`已触发 ${chosen.length} 项元数据刮削`)
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '刮削失败')
  }
}

async function confirmDeleteSelected() {
  const chosen = items.value.filter((f) => selectedPaths.value.includes(f.path))
  try {
    for (const f of chosen) {
      await apiPost('/storage/delete', {
        storage: currentStorage.value,
        path: f.path,
        name: f.name,
        type: f.type,
      })
    }
    toast.show(`已删除 ${chosen.length} 项`)
    delOpen.value = false
    await loadFiles()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除失败')
  }
}

onMounted(loadFiles)
</script>

<template>
  <AppShell title="文件管理">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button
          v-for="r in roots"
          :key="r.id"
          type="button"
          :class="{ on: currentStorage === r.id }"
          @click="switchStorage(r.id)"
        >
          {{ r.label }}
        </button>
      </div>
      <input
        v-model="keyword"
        type="search"
        placeholder="筛选当前目录文件名…"
        class="end"
        @keyup.enter="page = 1; loadFiles()"
      />
      <button type="button" class="btn" @click="loadFiles">刷新</button>
    </div>

    <!-- 面包屑 + 批量操作 -->
    <div class="panel path-bar between wrap">
      <div class="row wrap" style="gap: 4px">
        <template v-for="(b, idx) in breadcrumbs" :key="b.path">
          <span v-if="idx > 0" class="sub">/</span>
          <button type="button" class="link" @click="currentPath = b.path; page = 1; loadFiles()">
            {{ b.label }}
          </button>
        </template>
      </div>
      <div v-if="selectedPaths.length > 0" class="row wrap" style="gap: 8px">
        <span class="sub">已选 {{ selectedPaths.length }} 项</span>
        <button
          type="button"
          class="primary"
          @click="openOrganize(items.filter((i) => selectedPaths.includes(i.path)))"
        >
          批量整理
        </button>
        <button type="button" class="btn" @click="scrapeSelected">刮削</button>
        <button type="button" class="btn danger" @click="delOpen = true">删除</button>
      </div>
    </div>

    <div v-if="loading" class="panel empty">正在读取目录内容…</div>
    <div v-else-if="items.length === 0" class="panel empty">当前目录为空或存储源尚未配置。</div>

    <section v-else class="panel file-list">
      <div v-for="f in items" :key="f.path || f.name" class="line file-row">
        <input
          type="checkbox"
          :checked="selectedPaths.includes(f.path)"
          :aria-label="`选择 ${f.name}`"
          @change="toggleSelect(f.path)"
        />
        <AppIcon :name="f.type === 'dir' ? 'folder' : 'file'" />
        <button
          v-if="f.type === 'dir'"
          type="button"
          class="grow dir-btn"
          @click="enterFolder(f)"
        >
          <b class="clip">{{ f.name }}</b>
        </button>
        <div v-else class="grow">
          <b class="clip">{{ f.name }}</b>
          <small v-if="f.recognized_title">
            识别：{{ f.recognized_title }} {{ f.season_episode || '' }}
            <template v-if="f.resolution"> · {{ f.resolution }}</template>
          </small>
        </div>
        <span v-if="f.has_nfo" class="tag ok">已刮削</span>
        <span v-if="f.type !== 'dir'" class="sub">{{ formatBytes(f.size) }}</span>
        <button
          v-if="f.type !== 'dir'"
          type="button"
          class="btn"
          @click="openOrganize([f])"
        >
          整理
        </button>
      </div>
    </section>

    <div v-if="total > pageSize" class="between" style="margin-top: 16px">
      <button type="button" class="btn" :disabled="page <= 1" @click="page--; loadFiles()">上一页</button>
      <span class="sub">第 {{ page }} / {{ totalPages }} 页 · 共 {{ total }} 项</span>
      <button type="button" class="btn" :disabled="page >= totalPages" @click="page++; loadFiles()">下一页</button>
    </div>

    <!-- 手动整理弹窗 -->
    <AppDialog :open="orgOpen" title="手动整理文件" @close="orgOpen = false">
      <form class="col" @submit.prevent="submitOrganize">
        <small>共选择 {{ orgTargets.length }} 个文件/目录</small>
        <div class="field">
          <label for="f-st">目标存储源</label>
          <select id="f-st" v-model="orgTargetStorage">
            <option v-for="r in roots" :key="r.id" :value="r.id">{{ r.label }}</option>
          </select>
        </div>
        <div class="row">
          <div class="field grow">
            <label for="f-mode">整理方式</label>
            <select id="f-mode" v-model="orgMode">
              <option value="move">移动</option>
              <option value="copy">复制</option>
              <option value="link" :disabled="isRemote">硬链接{{ isRemote ? '（远程不可用）' : '' }}</option>
            </select>
          </div>
          <div class="field grow">
            <label for="f-ow">冲突策略</label>
            <select id="f-ow" v-model="orgOverwrite">
              <option value="never">跳过</option>
              <option value="size">按体积更大替换</option>
              <option value="always">直接替换</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="f-path">目标目录（留空走自动分类）</label>
          <input id="f-path" v-model="orgTargetPath" placeholder="/media/..." />
        </div>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="orgOpen = false">取消</button>
          <button type="submit" :class="orgOverwrite === 'always' ? 'btn danger' : 'primary'">
            {{ orgOverwrite === 'always' ? '确认替换整理' : '开始整理' }}
          </button>
        </div>
      </form>
    </AppDialog>

    <!-- 删除确认弹窗 -->
    <AppDialog :open="delOpen" title="删除文件" @close="delOpen = false">
      <p style="margin-bottom: 16px; color: var(--sub)">
        确定永久删除已选中的 <b style="color: var(--text)">{{ selectedPaths.length }}</b> 个文件或目录吗？此操作不可撤销。
      </p>
      <div class="between">
        <button type="button" class="btn" @click="delOpen = false">取消</button>
        <button type="button" class="btn danger" @click="confirmDeleteSelected">确认删除</button>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.path-bar { padding: 12px 18px; margin-bottom: 14px; }
.file-list { padding: 10px 18px; }
.file-row:hover { background: transparent; margin-inline: 0; padding-inline: 0; width: 100%; }
.dir-btn { justify-content: flex-start; }
</style>
