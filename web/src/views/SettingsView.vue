<script setup lang="ts">
import { onMounted, ref } from 'vue'
import QRCode from 'qrcode'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiGet, apiPost } from '@/api/client'
import { useThemeStore } from '@/stores/theme'
import { useUIStore } from '@/stores/ui'
import { useToastStore } from '@/stores/toast'

type SettingsSection = 'downloaders' | 'mediaservers' | 'storages' | 'rss' | 'notifications' | 'proxy' | 'appearance' | 'about'

interface DownloaderItem {
  name: string
  type: string
  enabled: boolean
  default?: boolean
  config: { host?: string; username?: string; password?: string; path_mapping?: string }
}

interface MediaServerItem {
  name: string
  type: string
  enabled: boolean
  config: { host?: string; apikey?: string; play_host?: string }
}

interface StorageItem {
  name: string
  type: string
  config: Record<string, string | number | boolean>
}

const theme = useThemeStore()
const ui = useUIStore()
const toast = useToastStore()

const activeSection = ref<SettingsSection>('downloaders')
const downloaders = ref<DownloaderItem[]>([])
const mediaservers = ref<MediaServerItem[]>([])
const storages = ref<StorageItem[]>([])

// 下载器弹窗
const dlOpen = ref(false)
const dlForm = ref<DownloaderItem>({
  name: '',
  type: 'qbittorrent',
  enabled: true,
  default: false,
  config: { host: 'http://127.0.0.1:8080', username: 'admin', password: '', path_mapping: '' },
})
const testingDl = ref(false)

// 媒体服务器弹窗
const msOpen = ref(false)
const msForm = ref<MediaServerItem>({
  name: '',
  type: 'emby',
  enabled: true,
  config: { host: 'http://127.0.0.1:8096', apikey: '', play_host: '' },
})
const testingMs = ref(false)

// 添加存储源弹窗（严格按后端实际支持的 6 种：本地、115、阿里云盘、SMB、Alist、rclone）
const storageTypes = [
  { id: 'local', label: '本地存储', hint: '本地磁盘或 CloudDrive2 挂载到本机的目录' },
  { id: 'u115', label: '115 网盘', hint: '支持扫码授权与网盘整理' },
  { id: 'alipan', label: '阿里云盘', hint: '支持扫码授权与网盘整理' },
  { id: 'smb', label: 'SMB', hint: '群晖 / 威联通 / Windows 局域网共享' },
  { id: 'alist', label: 'Alist', hint: '通过 Alist WebDAV / API 挂载' },
  { id: 'rclone', label: 'rclone', hint: '通过 rclone RC 接口接入远程存储' },
]
const stOpen = ref(false)
const stType = ref('smb')
const stForm = ref<Record<string, string>>({
  name: '',
  path: '/media',
  host: '',
  port: '445',
  share: '',
  username: '',
  password: '',
  url: '',
  remote: '',
})
const qrDataUrl = ref('')
const testingSt = ref(false)

// RSS & 网络代理
const envForm = ref({
  SUBSCRIBE_RSS_INTERVAL: '30',
  PROXY_HOST: '',
  TMDB_API_KEY: '',
})

// 通知（按定稿：只做 Telegram，不做企业微信与邮件）
const rawNotifications = ref<Array<Record<string, unknown>>>([])
const tgForm = ref({
  name: 'Telegram',
  enabled: true,
  bot_token: '',
  chat_id: '',
  api_url: 'https://api.telegram.org',
  quiet_start: '23:00',
  quiet_end: '08:00',
})
const testingTg = ref(false)

const navItems: Array<{ key: SettingsSection; label: string }> = [
  { key: 'downloaders', label: '下载器' },
  { key: 'mediaservers', label: '媒体服务器' },
  { key: 'storages', label: '存储源' },
  { key: 'rss', label: 'RSS 与元数据' },
  { key: 'notifications', label: '通知（Telegram）' },
  { key: 'proxy', label: '网络代理' },
  { key: 'appearance', label: '外观' },
  { key: 'about', label: '关于' },
]

async function loadAllSettings() {
  const [dl, ms, st, notif, env] = await Promise.allSettled([
    apiGet<{ value?: DownloaderItem[] } | DownloaderItem[]>('/system/setting/Downloaders'),
    apiGet<{ value?: MediaServerItem[] } | MediaServerItem[]>('/system/setting/MediaServers'),
    apiGet<{ value?: StorageItem[] } | StorageItem[]>('/system/setting/Storages'),
    apiGet<{ value?: Array<{ type?: string; enabled?: boolean; config?: Record<string, string> }> }>('/system/setting/Notifications'),
    apiGet<Record<string, string>>('/system/env'),
  ])

  if (dl.status === 'fulfilled') {
    const val = Array.isArray(dl.value) ? dl.value : dl.value?.value
    if (Array.isArray(val)) downloaders.value = val
  }
  if (ms.status === 'fulfilled') {
    const val = Array.isArray(ms.value) ? ms.value : ms.value?.value
    if (Array.isArray(val)) mediaservers.value = val
  }
  if (st.status === 'fulfilled') {
    const val = Array.isArray(st.value) ? st.value : st.value?.value
    if (Array.isArray(val)) storages.value = val
  }
  if (notif.status === 'fulfilled') {
    const list = Array.isArray(notif.value) ? notif.value : notif.value?.value
    if (Array.isArray(list)) {
      rawNotifications.value = list as unknown as Array<Record<string, unknown>>
    }
    const tg = Array.isArray(list) ? list.find((n) => (n.type || '').toLowerCase() === 'telegram') : null
    if (tg) {
      const cfg = (tg.config || {}) as Record<string, string>
      tgForm.value.name = (tg as unknown as { name?: string }).name || 'Telegram'
      tgForm.value.enabled = Boolean(tg.enabled)
      tgForm.value.bot_token = cfg.TELEGRAM_TOKEN || cfg.token || cfg.bot_token || ''
      tgForm.value.chat_id = cfg.TELEGRAM_CHAT_ID || cfg.chat_id || ''
      tgForm.value.api_url = cfg.API_URL || cfg.api_url || 'https://api.telegram.org'
    }
  }
  if (env.status === 'fulfilled' && env.value) {
    envForm.value.PROXY_HOST = String(env.value.PROXY_HOST || '')
    envForm.value.SUBSCRIBE_RSS_INTERVAL = String(env.value.SUBSCRIBE_RSS_INTERVAL || '30')
    envForm.value.TMDB_API_KEY = String(env.value.TMDB_API_KEY || '')
  }
}

async function testDownloader() {
  testingDl.value = true
  try {
    const res = await apiPost<{ success?: boolean; message?: string }>(
      '/download/clients/test',
      {
        type: dlForm.value.type,
        host: dlForm.value.config.host,
        username: dlForm.value.config.username,
        password: dlForm.value.config.password,
      },
      { rawEnvelope: true },
    )
    toast.show(res?.message || (res?.success ? '连接成功' : '连接失败'))
  } finally {
    testingDl.value = false
  }
}

async function saveDownloader() {
  if (!dlForm.value.name.trim()) {
    toast.show('请填写下载器名称')
    return
  }
  const idx = downloaders.value.findIndex((x) => x.name === dlForm.value.name)
  const copy = JSON.parse(JSON.stringify(dlForm.value)) as DownloaderItem
  if (idx >= 0) downloaders.value[idx] = copy
  else downloaders.value.push(copy)
  try {
    await apiPost('/system/setting/Downloaders', downloaders.value)
    toast.show('已保存下载器配置')
    dlOpen.value = false
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

async function testMediaServer() {
  testingMs.value = true
  try {
    const res = await apiPost<{ success?: boolean; message?: string }>(
      '/mediaserver/clients/test',
      { type: msForm.value.type, host: msForm.value.config.host, apikey: msForm.value.config.apikey },
      { rawEnvelope: true },
    )
    toast.show(res?.message || (res?.success ? '连接成功' : '连接失败'))
  } finally {
    testingMs.value = false
  }
}

async function saveMediaServer() {
  if (!msForm.value.name.trim()) {
    toast.show('请填写媒体服务器名称')
    return
  }
  const idx = mediaservers.value.findIndex((x) => x.name === msForm.value.name)
  const copy = JSON.parse(JSON.stringify(msForm.value)) as MediaServerItem
  if (idx >= 0) mediaservers.value[idx] = copy
  else mediaservers.value.push(copy)
  try {
    await apiPost('/system/setting/MediaServers', mediaservers.value)
    toast.show('已保存媒体服务器配置')
    msOpen.value = false
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

async function loadStorageQRCode(typeId: string) {
  qrDataUrl.value = ''
  try {
    const res = await apiGet<{ codeContent?: string; qrcode?: string; url?: string }>(`/storage/qrcode/${typeId}`)
    const content = res?.codeContent || res?.qrcode || res?.url
    if (content) {
      qrDataUrl.value = await QRCode.toDataURL(content, { width: 180, margin: 1 })
    }
  } catch {
    qrDataUrl.value = ''
  }
}

function openAddStorage(typeId = 'smb') {
  stType.value = typeId
  stForm.value = { name: '', path: '/media', host: '', port: '445', share: '', username: '', password: '', url: '', remote: '' }
  qrDataUrl.value = ''
  stOpen.value = true
  if (typeId === 'u115' || typeId === 'alipan') {
    loadStorageQRCode(typeId)
  }
}

async function testStorage() {
  testingSt.value = true
  try {
    const res = await apiPost<{ success?: boolean; message?: string }>(
      `/storage/test/${stType.value}`,
      {
        type: stType.value,
        host: stForm.value.host,
        port: Number(stForm.value.port) || 445,
        path: stForm.value.path,
        url: stForm.value.url,
      },
      { rawEnvelope: true },
    )
    toast.show(res?.message || (res?.success ? '存储连接正常' : '连接失败'))
  } finally {
    testingSt.value = false
  }
}

async function saveStorage() {
  const name = stForm.value.name.trim() || storageTypes.find((t) => t.id === stType.value)?.label || stType.value
  const entry: StorageItem = {
    name,
    type: stType.value,
    config: { ...stForm.value },
  }
  storages.value.push(entry)
  try {
    await apiPost('/system/setting/Storages', storages.value)
    toast.show(`已保存存储源：${name}`)
    stOpen.value = false
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

async function saveTelegram() {
  try {
    const existingIdx = rawNotifications.value.findIndex(
      (n) => String(n.type || '').toLowerCase() === 'telegram',
    )
    const prev = existingIdx >= 0 ? rawNotifications.value[existingIdx] : {}
    const prevCfg = (prev.config && typeof prev.config === 'object' ? prev.config : {}) as Record<string, unknown>
    const updated = {
      ...prev,
      name: tgForm.value.name || String(prev.name || 'Telegram'),
      type: 'telegram',
      enabled: tgForm.value.enabled,
      config: {
        ...prevCfg,
        TELEGRAM_TOKEN: tgForm.value.bot_token.trim(),
        TELEGRAM_CHAT_ID: tgForm.value.chat_id.trim(),
        API_URL: tgForm.value.api_url.trim() || 'https://api.telegram.org',
      },
    }
    const nextList = [...rawNotifications.value]
    if (existingIdx >= 0) nextList[existingIdx] = updated
    else nextList.push(updated)
    rawNotifications.value = nextList
    await apiPost('/system/setting/Notifications', nextList)
    toast.show('已保存 Telegram 通知配置')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

async function testTelegram() {
  testingTg.value = true
  try {
    const res = await apiPost<{ success?: boolean; message?: string }>(
      '/notification/test',
      {
        bot_token: tgForm.value.bot_token,
        chat_id: tgForm.value.chat_id,
        api_url: tgForm.value.api_url,
      },
      { rawEnvelope: true },
    )
    toast.show(res?.message || (res?.success ? '已发送测试消息' : '发送失败'))
  } finally {
    testingTg.value = false
  }
}

async function saveEnvSettings() {
  try {
    await apiPost('/system/env', {
      PROXY_HOST: envForm.value.PROXY_HOST.trim(),
      SUBSCRIBE_RSS_INTERVAL: envForm.value.SUBSCRIBE_RSS_INTERVAL.trim(),
      TMDB_API_KEY: envForm.value.TMDB_API_KEY.trim(),
    })
    toast.show('已保存系统参数设置')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

onMounted(async () => {
  await Promise.all([ui.loadUIMeta(), loadAllSettings()])
})
</script>

<template>
  <AppShell title="设置">
    <div class="split-grid settings-grid">
      <nav class="panel settings-nav" aria-label="设置分类">
        <button
          v-for="item in navItems"
          :key="item.key"
          type="button"
          class="nav-item"
          :class="{ on: activeSection === item.key }"
          @click="activeSection = item.key"
        >
          {{ item.label }}
        </button>
        <hr style="margin: 10px 6px; border: 0; border-top: 1px solid var(--line)" />
        <router-link to="/settings/rules" class="nav-item">
          规则设置
          <AppIcon name="right" :size="15" class="end" />
        </router-link>
      </nav>

      <section class="panel settings-body">
        <!-- 下载器 -->
        <div v-if="activeSection === 'downloaders'">
          <div class="between" style="margin-bottom: 14px">
            <div>
              <h2>下载器</h2>
              <small>配置 qBittorrent / Transmission / rTorrent 及容器路径映射</small>
            </div>
            <button type="button" class="primary" @click="dlOpen = true">
              <AppIcon name="plus" />
              添加下载器
            </button>
          </div>
          <div v-if="downloaders.length === 0" class="empty">暂未配置下载器。</div>
          <div v-for="(d, idx) in downloaders" :key="idx" class="line">
            <div class="grow">
              <b>{{ d.name }}</b>
              <small>{{ d.type }} · {{ d.config?.host || '未填地址' }}</small>
            </div>
            <span class="tag" :class="d.enabled ? 'ok' : 'sub'">{{ d.enabled ? '已启用' : '已停用' }}</span>
            <button type="button" class="btn" @click="dlForm = JSON.parse(JSON.stringify(d)); dlOpen = true">编辑</button>
          </div>
        </div>

        <!-- 媒体服务器 -->
        <div v-else-if="activeSection === 'mediaservers'">
          <div class="between" style="margin-bottom: 14px">
            <div>
              <h2>媒体服务器</h2>
              <small>接入 Emby / Jellyfin / Plex 同步已入库状态</small>
            </div>
            <button type="button" class="primary" @click="msOpen = true">
              <AppIcon name="plus" />
              添加媒体服务器
            </button>
          </div>
          <div v-if="mediaservers.length === 0" class="empty">暂未配置媒体服务器。</div>
          <div v-for="(m, idx) in mediaservers" :key="idx" class="line">
            <div class="grow">
              <b>{{ m.name }}</b>
              <small>{{ m.type }} · {{ m.config?.host }}</small>
            </div>
            <span class="tag" :class="m.enabled ? 'ok' : 'sub'">{{ m.enabled ? '已启用' : '已停用' }}</span>
            <button type="button" class="btn" @click="msForm = JSON.parse(JSON.stringify(m)); msOpen = true">编辑</button>
          </div>
        </div>

        <!-- 存储源 -->
        <div v-else-if="activeSection === 'storages'">
          <div class="between" style="margin-bottom: 14px">
            <div>
              <h2>存储源</h2>
              <small>支持本地、115 网盘、阿里云盘、SMB、Alist、rclone。CloudDrive2 挂载到本机的目录请直接按「本地存储」添加。</small>
            </div>
            <button type="button" class="primary" @click="openAddStorage('smb')">
              <AppIcon name="plus" />
              添加存储源
            </button>
          </div>
          <div v-if="storages.length === 0" class="empty">当前使用默认本地存储，点击右上角可添加更多网盘或 NAS 存储源。</div>
          <div v-for="(s, idx) in storages" :key="idx" class="line">
            <div class="grow">
              <b>{{ s.name }}</b>
              <small>{{ s.type }}</small>
            </div>
            <span class="tag ok">已配置</span>
          </div>
        </div>

        <!-- RSS 与元数据 -->
        <div v-else-if="activeSection === 'rss'" class="col">
          <h2>RSS 与元数据</h2>
          <div class="field">
            <label for="env-rss">订阅 RSS 检查间隔（分钟）</label>
            <input id="env-rss" v-model="envForm.SUBSCRIBE_RSS_INTERVAL" type="number" min="5" />
          </div>
          <div class="field">
            <label for="env-tmdb">TMDB API Key（可选，留空使用默认）</label>
            <input id="env-tmdb" v-model="envForm.TMDB_API_KEY" placeholder="留空保持默认" />
          </div>
          <div>
            <button type="button" class="primary" @click="saveEnvSettings">保存设置</button>
          </div>
        </div>

        <!-- 通知（只做 Telegram） -->
        <div v-else-if="activeSection === 'notifications'" class="col">
          <div>
            <h2>通知 · Telegram</h2>
            <small>仅启用 Telegram 机器人推送入库、下载出错、整理失败与站点异常提醒</small>
          </div>
          <label class="check">
            <input v-model="tgForm.enabled" type="checkbox" />
            启用 Telegram 通知
          </label>
          <div class="field">
            <label for="tg-token">Bot Token</label>
            <input id="tg-token" v-model="tgForm.bot_token" placeholder="123456:ABC-DEF..." />
          </div>
          <div class="field">
            <label for="tg-chat">Chat ID</label>
            <input id="tg-chat" v-model="tgForm.chat_id" placeholder="用户或群组 Chat ID" />
          </div>
          <div class="field">
            <label for="tg-api">自定义 API 地址（反代可选）</label>
            <input id="tg-api" v-model="tgForm.api_url" placeholder="https://api.telegram.org" />
          </div>
          <div class="row">
            <div class="field grow">
              <label for="tg-qs">免打扰开始</label>
              <input id="tg-qs" v-model="tgForm.quiet_start" type="time" />
            </div>
            <div class="field grow">
              <label for="tg-qe">免打扰结束</label>
              <input id="tg-qe" v-model="tgForm.quiet_end" type="time" />
            </div>
          </div>
          <div class="row">
            <button type="button" class="primary" @click="saveTelegram">保存 Telegram 配置</button>
            <button type="button" class="btn" :disabled="testingTg" @click="testTelegram">
              {{ testingTg ? '发送中…' : '发送测试消息' }}
            </button>
          </div>
        </div>

        <!-- 网络代理 -->
        <div v-else-if="activeSection === 'proxy'" class="col">
          <h2>网络代理</h2>
          <div class="field">
            <label for="env-proxy">代理地址（HTTP / SOCKS5）</label>
            <input id="env-proxy" v-model="envForm.PROXY_HOST" placeholder="http://127.0.0.1:7890" />
          </div>
          <div>
            <button type="button" class="primary" @click="saveEnvSettings">保存代理配置</button>
          </div>
        </div>

        <!-- 外观与界面版本 -->
        <div v-else-if="activeSection === 'appearance'" class="col">
          <h2>外观</h2>
          <div class="between opt-row">
            <div>
              <b>主题配色</b>
              <small>默认深色影院（#07080B + 琥珀金），也可切换为暖白浅色（玫红主色）</small>
            </div>
            <div class="pill-tabs">
              <button type="button" :class="{ on: !theme.isLight }" @click="theme.apply(false)">深色影院</button>
              <button type="button" :class="{ on: theme.isLight }" @click="theme.apply(true)">浅色暖白</button>
            </div>
          </div>

          <hr style="border: 0; border-top: 1px solid var(--line)" />

          <div class="between opt-row wrap">
            <div>
              <b>界面版本</b>
              <small>当前为 MoviePilot-Go 新界面（今日入库）。如遇兼容问题可随时切换回官方 V2 经典界面。</small>
            </div>
            <div class="row">
              <span class="tag gold">当前：新界面</span>
              <a
                v-if="ui.meta.legacy_available"
                href="/ui/switch?mode=legacy&redirect=/"
                class="btn"
              >
                切换到官方 V2 经典界面
              </a>
            </div>
          </div>
        </div>

        <!-- 关于与 GPL-3.0 声明 -->
        <div v-else-if="activeSection === 'about'" class="col">
          <h2>关于 MoviePilot-Go</h2>
          <dl>
            <dt>当前版本</dt>
            <dd><b>{{ ui.meta.version }}</b></dd>
            <dt>界面版本</dt>
            <dd>今日入库（Vue 3 + TypeScript + 原生 CSS 变量）</dd>
            <dt>开源协议</dt>
            <dd>GNU General Public License v3.0 (GPL-3.0)</dd>
            <dt>版权与免责</dt>
            <dd>
              Copyright (C) 2026 MoviePilot Go contributors. 本程序按 GPL-3.0 协议分发，不提供任何形式的担保。
              原始 API 契约与经典前端源自上游 MoviePilot（jxxghp）。
            </dd>
          </dl>
        </div>
      </section>
    </div>

    <!-- 添加下载器弹窗 -->
    <AppDialog :open="dlOpen" title="配置下载器" @close="dlOpen = false">
      <form class="col" @submit.prevent="saveDownloader">
        <div class="row">
          <div class="field grow">
            <label for="dl-n">名称</label>
            <input id="dl-n" v-model="dlForm.name" required placeholder="qBittorrent" />
          </div>
          <div class="field grow">
            <label for="dl-t">类型</label>
            <select id="dl-t" v-model="dlForm.type">
              <option value="qbittorrent">qBittorrent</option>
              <option value="transmission">Transmission</option>
              <option value="rtorrent">rTorrent</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="dl-h">服务地址</label>
          <input id="dl-h" v-model="dlForm.config.host" placeholder="http://127.0.0.1:8080" />
        </div>
        <div class="row">
          <div class="field grow">
            <label for="dl-u">用户名</label>
            <input id="dl-u" v-model="dlForm.config.username" />
          </div>
          <div class="field grow">
            <label for="dl-p">密码</label>
            <input id="dl-p" v-model="dlForm.config.password" type="password" />
          </div>
        </div>
        <div class="field">
          <label for="dl-map">路径映射（可选，每行 远程路径:本地路径）</label>
          <textarea id="dl-map" v-model="dlForm.config.path_mapping" rows="2" placeholder="/downloads:/mnt/downloads"></textarea>
        </div>
        <label class="check">
          <input v-model="dlForm.enabled" type="checkbox" />
          启用该下载器
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" :disabled="testingDl" @click="testDownloader">
            {{ testingDl ? '测试中…' : '测试连接' }}
          </button>
          <div class="row">
            <button type="button" class="btn" @click="dlOpen = false">取消</button>
            <button type="submit" class="primary">保存</button>
          </div>
        </div>
      </form>
    </AppDialog>

    <!-- 添加媒体服务器弹窗 -->
    <AppDialog :open="msOpen" title="配置媒体服务器" @close="msOpen = false">
      <form class="col" @submit.prevent="saveMediaServer">
        <div class="row">
          <div class="field grow">
            <label for="ms-n">名称</label>
            <input id="ms-n" v-model="msForm.name" required placeholder="Emby" />
          </div>
          <div class="field grow">
            <label for="ms-t">类型</label>
            <select id="ms-t" v-model="msForm.type">
              <option value="emby">Emby</option>
              <option value="jellyfin">Jellyfin</option>
              <option value="plex">Plex</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="ms-h">服务器地址</label>
          <input id="ms-h" v-model="msForm.config.host" placeholder="http://127.0.0.1:8096" />
        </div>
        <div class="field">
          <label for="ms-k">API Key / Token</label>
          <input id="ms-k" v-model="msForm.config.apikey" />
        </div>
        <label class="check">
          <input v-model="msForm.enabled" type="checkbox" />
          启用该媒体服务器
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" :disabled="testingMs" @click="testMediaServer">
            {{ testingMs ? '测试中…' : '测试连接' }}
          </button>
          <div class="row">
            <button type="button" class="btn" @click="msOpen = false">取消</button>
            <button type="submit" class="primary">保存</button>
          </div>
        </div>
      </form>
    </AppDialog>

    <!-- 添加存储源弹窗（6种支持类型） -->
    <AppDialog :open="stOpen" title="添加存储源" wide @close="stOpen = false">
      <div class="pill-tabs" style="margin-bottom: 14px">
        <button
          v-for="t in storageTypes"
          :key="t.id"
          type="button"
          :class="{ on: stType === t.id }"
          @click="stType = t.id; if (t.id === 'u115' || t.id === 'alipan') loadStorageQRCode(t.id)"
        >
          {{ t.label }}
        </button>
      </div>
      <small style="margin-bottom: 12px">{{ storageTypes.find((t) => t.id === stType)?.hint }}</small>

      <form class="col" @submit.prevent="saveStorage">
        <div class="field">
          <label for="st-n">显示名称</label>
          <input id="st-n" v-model="stForm.name" placeholder="例如：群晖 NAS / 115 网盘" />
        </div>

        <template v-if="stType === 'local'">
          <div class="field">
            <label for="st-path">本地目录路径</label>
            <input id="st-path" v-model="stForm.path" placeholder="/media" />
          </div>
        </template>

        <template v-else-if="stType === 'u115' || stType === 'alipan'">
          <div class="qr-box">
            <img v-if="qrDataUrl" :src="qrDataUrl" alt="扫码授权二维码" width="180" height="180" />
            <small v-else>点击下方按钮获取授权二维码（需联网环境）</small>
            <button type="button" class="btn" style="margin-top: 8px" @click="loadStorageQRCode(stType)">
              刷新授权二维码
            </button>
          </div>
        </template>

        <template v-else-if="stType === 'smb'">
          <div class="row">
            <div class="field grow">
              <label for="smb-h">主机 IP</label>
              <input id="smb-h" v-model="stForm.host" placeholder="192.168.1.20" />
            </div>
            <div class="field" style="width: 110px">
              <label for="smb-pt">端口</label>
              <input id="smb-pt" v-model="stForm.port" placeholder="445" />
            </div>
          </div>
          <div class="field">
            <label for="smb-s">共享名</label>
            <input id="smb-s" v-model="stForm.share" placeholder="media" />
          </div>
          <div class="row">
            <div class="field grow">
              <label for="smb-u">用户名</label>
              <input id="smb-u" v-model="stForm.username" />
            </div>
            <div class="field grow">
              <label for="smb-p">密码</label>
              <input id="smb-p" v-model="stForm.password" type="password" />
            </div>
          </div>
        </template>

        <template v-else-if="stType === 'alist'">
          <div class="field">
            <label for="al-u">Alist 地址</label>
            <input id="al-u" v-model="stForm.url" placeholder="http://127.0.0.1:5244" />
          </div>
          <div class="row">
            <div class="field grow">
              <label for="al-user">用户名</label>
              <input id="al-user" v-model="stForm.username" />
            </div>
            <div class="field grow">
              <label for="al-pass">密码</label>
              <input id="al-pass" v-model="stForm.password" type="password" />
            </div>
          </div>
        </template>

        <template v-else-if="stType === 'rclone'">
          <div class="field">
            <label for="rc-u">rclone RC 地址</label>
            <input id="rc-u" v-model="stForm.url" placeholder="http://127.0.0.1:5572" />
          </div>
          <div class="field">
            <label for="rc-fs">Remote 名称</label>
            <input id="rc-fs" v-model="stForm.remote" placeholder="gdrive:" />
          </div>
        </template>

        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" :disabled="testingSt" @click="testStorage">
            {{ testingSt ? '测试中…' : '测试连接' }}
          </button>
          <div class="row">
            <button type="button" class="btn" @click="stOpen = false">取消</button>
            <button type="submit" class="primary">保存存储源</button>
          </div>
        </div>
      </form>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.settings-grid { grid-template-columns: 220px minmax(0, 1fr); }
.settings-nav { padding: 10px; display: flex; flex-direction: column; gap: 2px; }
.nav-item {
  width: 100%;
  justify-content: flex-start;
  padding: 9px 12px;
  border-radius: 9px;
  color: var(--sub);
  font-size: 14px;
}
.nav-item:hover { background: var(--raised); color: var(--text); }
.nav-item.on { background: var(--pressed); color: var(--accent); font-weight: 600; }
.settings-body { padding: 22px; }
.opt-row { padding: 8px 0; }
.qr-box {
  display: flex;
  flex-direction: column;
  align-items: center;
  padding: 16px;
  background: var(--raised);
  border-radius: 12px;
}
@media (max-width: 900px) {
  .settings-grid { grid-template-columns: 1fr; }
}
</style>
