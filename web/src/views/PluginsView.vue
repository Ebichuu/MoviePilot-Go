<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppShell from '@/layouts/AppShell.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiDelete, apiGet, apiPost, apiPut } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface PluginItem {
  id: string
  plugin_name: string
  plugin_desc?: string
  plugin_version?: string
  plugin_author?: string
  installed?: boolean
  state?: boolean
  last_run_at?: string
  last_error?: string
}

const toast = useToastStore()

const activeTab = ref<'installed' | 'available'>('installed')
const loading = ref(true)
const plugins = ref<PluginItem[]>([])
const keyword = ref('')

// 插件设置弹窗
const configTarget = ref<PluginItem | null>(null)
const configJson = ref('{}')

// 插件日志弹窗
const logTarget = ref<PluginItem | null>(null)
const logLines = ref<string[]>([])
const loadingLogs = ref(false)

const filtered = computed(() => {
  const q = keyword.value.trim().toLowerCase()
  return plugins.value.filter((p) => {
    const isInstalled = Boolean(p.installed)
    if (activeTab.value === 'installed' && !isInstalled) return false
    if (activeTab.value === 'available' && isInstalled) return false
    if (!q) return true
    return `${p.plugin_name} ${p.plugin_desc || ''} ${p.id}`.toLowerCase().includes(q)
  })
})

async function loadPlugins() {
  loading.value = true
  try {
    const [inst, market] = await Promise.allSettled([
      apiGet<PluginItem[]>('/plugin', { state: 'installed' }),
      apiGet<PluginItem[]>('/plugin', { state: 'market' }),
    ])
    const map = new Map<string, PluginItem>()
    if (market.status === 'fulfilled' && Array.isArray(market.value)) {
      for (const p of market.value) map.set(p.id, { ...p, installed: false })
    }
    if (inst.status === 'fulfilled' && Array.isArray(inst.value)) {
      for (const p of inst.value) map.set(p.id, { ...p, installed: true })
    }
    plugins.value = Array.from(map.values())
  } finally {
    loading.value = false
  }
}

async function installPlugin(p: PluginItem) {
  try {
    await apiGet(`/plugin/install/${encodeURIComponent(p.id)}`)
    toast.show(`已安装内置插件：${p.plugin_name}`)
    await loadPlugins()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '安装失败')
  }
}

async function toggleEnabled(p: PluginItem) {
  const next = !p.state
  try {
    await apiPost(`/plugin/${encodeURIComponent(p.id)}/state`, { enabled: next })
    p.state = next
    toast.show(next ? `已启用 ${p.plugin_name}` : `已停用 ${p.plugin_name}`)
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '切换状态失败')
  }
}

async function openConfig(p: PluginItem) {
  configTarget.value = p
  configJson.value = '{}'
  try {
    const cfg = await apiGet<Record<string, unknown>>(`/plugin/${encodeURIComponent(p.id)}`)
    configJson.value = JSON.stringify(cfg || {}, null, 2)
  } catch {
    configJson.value = '{}'
  }
}

async function saveConfig() {
  if (!configTarget.value) return
  try {
    const parsed = JSON.parse(configJson.value)
    await apiPut(`/plugin/${encodeURIComponent(configTarget.value.id)}`, parsed)
    toast.show('插件设置已保存')
    configTarget.value = null
  } catch (err) {
    toast.show(err instanceof Error ? err.message : 'JSON 格式无效或保存失败')
  }
}

async function runNow(p: PluginItem) {
  try {
    await apiPost(`/plugin/${encodeURIComponent(p.id)}/action`, { action: 'run' })
    toast.show(`已触发插件「${p.plugin_name}」立即运行`)
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '触发运行失败')
  }
}

async function openLogs(p: PluginItem) {
  logTarget.value = p
  loadingLogs.value = true
  logLines.value = []
  try {
    const res = await apiGet<{ logs?: string[] }>(`/plugin/${encodeURIComponent(p.id)}/logs`)
    logLines.value = res?.logs || []
  } finally {
    loadingLogs.value = false
  }
}

async function uninstallPlugin(p: PluginItem) {
  try {
    await apiDelete(`/plugin/${encodeURIComponent(p.id)}`)
    toast.show(`已卸载 ${p.plugin_name}`)
    await loadPlugins()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '卸载失败')
  }
}

onMounted(loadPlugins)
</script>

<template>
  <AppShell title="插件">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button type="button" :class="{ on: activeTab === 'installed' }" @click="activeTab = 'installed'">已安装</button>
        <button type="button" :class="{ on: activeTab === 'available' }" @click="activeTab = 'available'">可安装</button>
      </div>
      <input v-model="keyword" type="search" placeholder="筛选内置插件…" style="width: min(260px, 100%)" />
      <small class="end">仅列出程序内置插件，随 MoviePilot-Go 版本同步更新，无需单独更新。</small>
    </div>

    <div v-if="loading" class="panel empty">正在读取内置插件列表…</div>
    <div v-else-if="filtered.length === 0" class="panel empty">
      {{ activeTab === 'installed' ? '暂无已安装的内置插件，可切换到「可安装」查看。' : '所有内置插件均已安装。' }}
    </div>

    <div v-else class="plugin-grid">
      <article v-for="p in filtered" :key="p.id" class="panel plugin-card">
        <div class="between">
          <div>
            <h3>{{ p.plugin_name }}</h3>
            <small>{{ p.id }} · v{{ p.plugin_version || '1.0.0' }}</small>
          </div>
          <span v-if="p.installed" class="tag" :class="p.last_error ? 'bad' : p.state ? 'ok' : 'sub'">
            {{ p.last_error ? '上次出错' : p.state ? '已启用' : '已停用' }}
          </span>
        </div>

        <p class="desc">{{ p.plugin_desc || '程序内置扩展能力。' }}</p>
        <small v-if="p.last_error" class="bad">{{ p.last_error }}</small>

        <div class="row wrap" style="margin-top: 14px; gap: 6px">
          <template v-if="p.installed">
            <button type="button" class="primary" @click="runNow(p)">立即运行</button>
            <button type="button" class="btn" @click="openConfig(p)">设置</button>
            <button type="button" class="btn" @click="openLogs(p)">运行日志</button>
            <button type="button" class="btn" @click="toggleEnabled(p)">
              {{ p.state ? '停用' : '启用' }}
            </button>
            <button type="button" class="btn danger" @click="uninstallPlugin(p)">卸载</button>
          </template>
          <button v-else type="button" class="primary" @click="installPlugin(p)">安装</button>
        </div>
      </article>
    </div>

    <AppDialog
      :open="Boolean(configTarget)"
      :title="configTarget ? `${configTarget.plugin_name} · 插件设置` : '插件设置'"
      @close="configTarget = null"
    >
      <div class="col">
        <div class="field">
          <label for="plg-cfg">配置项 (JSON)</label>
          <textarea id="plg-cfg" v-model="configJson" rows="10" class="mono"></textarea>
        </div>
        <div class="between">
          <button type="button" class="btn" @click="configTarget = null">取消</button>
          <button type="button" class="primary" @click="saveConfig">保存配置</button>
        </div>
      </div>
    </AppDialog>

    <AppDialog
      :open="Boolean(logTarget)"
      :title="logTarget ? `${logTarget.plugin_name} · 运行日志` : '插件日志'"
      wide
      @close="logTarget = null"
    >
      <div v-if="loadingLogs" class="empty">正在加载日志…</div>
      <div v-else-if="logLines.length === 0" class="empty">暂无运行日志记录。</div>
      <pre v-else class="log-view">{{ logLines.join('\n') }}</pre>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.plugin-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(330px, 1fr));
  gap: 16px;
}
.plugin-card { padding: 18px 20px; display: flex; flex-direction: column; gap: 8px; }
.desc { color: var(--sub); font-size: 13px; line-height: 1.55; }
.log-view {
  background: var(--raised);
  padding: 14px;
  border-radius: 10px;
  max-height: 55vh;
  overflow: auto;
  font-size: 12px;
  line-height: 1.6;
  white-space: pre-wrap;
}
</style>
