<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import { useThemeStore } from '@/stores/theme'
import { useUIStore } from '@/stores/ui'
import { formatBytes, formatSpeed } from '@/api/client'

const props = defineProps<{
  title?: string
  subtitle?: string
  badge?: string | number
}>()

const route = useRoute()
const router = useRouter()
const theme = useThemeStore()
const ui = useUIStore()

const moreDlgRef = ref<HTMLDialogElement | null>(null)
let pollTimer: ReturnType<typeof setInterval> | null = null

const pageTitle = computed(() => props.title || (route.meta.title as string) || '今天')
const activeKey = computed(() => (route.meta.nav as string) || 'today')

const primaryNav = computed(() => [
  { key: 'today', label: '今天', icon: 'home', to: '/' },
  { key: 'discover', label: '发现', icon: 'compass', to: '/discover' },
  {
    key: 'subscriptions',
    label: '订阅',
    icon: 'bookmark',
    to: '/subscriptions',
    count: ui.counters.subscribeCount > 0 ? String(ui.counters.subscribeCount) : '',
  },
  { key: 'search', label: '搜索', icon: 'search', to: '/search' },
  { key: 'calendar', label: '日历', icon: 'cal', to: '/calendar' },
])

const mediaNav = computed(() => [
  {
    key: 'downloads',
    label: '下载',
    icon: 'down',
    to: '/downloads',
    count: ui.counters.downloadingCount > 0 ? String(ui.counters.downloadingCount) : '',
  },
  { key: 'library', label: '媒体库', icon: 'stack', to: '/library' },
  { key: 'history', label: '整理记录', icon: 'clock', to: '/history' },
  { key: 'files', label: '文件管理', icon: 'files', to: '/files' },
])

const opsNav = computed(() => [
  {
    key: 'sites',
    label: '站点',
    icon: 'globe',
    to: '/sites',
    alert: ui.counters.sitesFault,
  },
  { key: 'plugins', label: '插件', icon: 'plugins', to: '/plugins' },
  { key: 'workflows', label: '工作流', icon: 'flows', to: '/workflows' },
  { key: 'system', label: '系统', icon: 'system', to: '/system' },
  { key: 'settings', label: '设置', icon: 'settings', to: '/settings' },
])

const mobileTabs = [
  { key: 'today', label: '今天', icon: 'home', to: '/' },
  { key: 'subscriptions', label: '订阅', icon: 'bookmark', to: '/subscriptions' },
  { key: 'search', label: '搜索', icon: 'search', to: '/search' },
  { key: 'downloads', label: '下载', icon: 'down', to: '/downloads' },
]

const mobileMoreLinks = [
  { key: 'discover', label: '发现', icon: 'compass', to: '/discover' },
  { key: 'calendar', label: '日历', icon: 'cal', to: '/calendar' },
  { key: 'library', label: '媒体库', icon: 'stack', to: '/library' },
  { key: 'history', label: '整理记录', icon: 'clock', to: '/history' },
  { key: 'files', label: '文件管理', icon: 'files', to: '/files' },
  { key: 'sites', label: '站点', icon: 'globe', to: '/sites' },
  { key: 'plugins', label: '插件', icon: 'plugins', to: '/plugins' },
  { key: 'workflows', label: '工作流', icon: 'flows', to: '/workflows' },
  { key: 'system', label: '系统', icon: 'system', to: '/system' },
  { key: 'settings', label: '设置', icon: 'settings', to: '/settings' },
  { key: 'rules', label: '规则设置', icon: 'list', to: '/settings/rules' },
  { key: 'account', label: '账号', icon: 'account', to: '/account' },
]

const isMoreActive = computed(() => !mobileTabs.some((t) => t.key === activeKey.value))

const todayLabel = computed(() => {
  if (activeKey.value !== 'today') return props.subtitle || ''
  const now = new Date()
  const weekdays = ['周日', '周一', '周二', '周三', '周四', '周五', '周六']
  return `${now.getMonth() + 1}月${now.getDate()}日　${weekdays[now.getDay()]}`
})

function goSearch() {
  if (route.path !== '/search') {
    router.push('/search')
  } else {
    const input = document.querySelector<HTMLInputElement>('#search-input')
    input?.focus()
    input?.select()
  }
}

function openMore() {
  if (moreDlgRef.value && !moreDlgRef.value.open) {
    moreDlgRef.value.showModal()
  }
}

function closeMore() {
  if (moreDlgRef.value?.open) {
    moreDlgRef.value.close()
  }
}

function onMoreBackdropClick(e: MouseEvent) {
  const dlg = moreDlgRef.value
  if (!dlg || e.target !== dlg) return
  if (e.clientY < dlg.getBoundingClientRect().top) {
    closeMore()
  }
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === '/' && !/INPUT|SELECT|TEXTAREA/.test((e.target as HTMLElement)?.tagName || '')) {
    const openDlg = document.querySelector('dialog[open]')
    if (!openDlg) {
      e.preventDefault()
      goSearch()
    }
  }
}

onMounted(() => {
  document.addEventListener('keydown', onKeydown)
  ui.refreshShellCounters()
  pollTimer = setInterval(() => {
    ui.refreshShellCounters()
  }, 15000)
})

onBeforeUnmount(() => {
  document.removeEventListener('keydown', onKeydown)
  if (pollTimer) clearInterval(pollTimer)
})
</script>

<template>
  <aside class="app-side" aria-label="主导航">
    <router-link class="logo" to="/">
      <svg viewBox="0 0 32 32" aria-hidden="true" fill="currentColor">
        <path d="M1 24 8 5l8 10L28 3l-6 24-6-6 6-10-11 13 1-7-4-5-2 12Z" />
      </svg>
      <b>MoviePilot</b>
    </router-link>

    <router-link
      v-for="item in primaryNav"
      :key="item.key"
      :to="item.to"
      class="nav"
      :class="{ on: activeKey === item.key }"
    >
      <AppIcon :name="item.icon" />
      {{ item.label }}
      <span v-if="item.count">{{ item.count }}</span>
    </router-link>

    <hr />

    <router-link
      v-for="item in mediaNav"
      :key="item.key"
      :to="item.to"
      class="nav"
      :class="{ on: activeKey === item.key }"
    >
      <AppIcon :name="item.icon" />
      {{ item.label }}
      <span v-if="item.count">{{ item.count }}</span>
    </router-link>

    <hr />

    <router-link
      v-for="item in opsNav"
      :key="item.key"
      :to="item.to"
      class="nav"
      :class="{ on: activeKey === item.key }"
    >
      <AppIcon :name="item.icon" />
      {{ item.label }}
      <span v-if="item.alert" class="bad" title="有异常站点">!</span>
    </router-link>

    <router-link
      to="/settings/rules"
      class="nav ruleNav"
      :class="{ on: activeKey === 'rules' }"
      aria-label="规则设置"
    >
      规则设置
    </router-link>

    <div class="disk">
      <div class="row">
        <AppIcon name="disk" />
        <b>
          {{ ui.counters.localTotalBytes > 0 ? `剩余 ${formatBytes(ui.counters.localFreeBytes)}` : '本地存储' }}
        </b>
      </div>
      {{ ui.counters.localTotalBytes > 0 ? `存储 · 共 ${formatBytes(ui.counters.localTotalBytes)}` : '实时空间统计' }}
    </div>

    <router-link
      to="/account"
      class="nav accountNav"
      :class="{ on: activeKey === 'account' }"
      aria-label="账号"
    >
      <AppIcon name="account" />
      账号
    </router-link>
  </aside>

  <main class="app-main">
    <header class="app-toolbar">
      <h1>{{ pageTitle }}</h1>
      <span v-if="todayLabel" class="sub">{{ todayLabel }}</span>
      <span v-if="badge !== undefined && badge !== ''" class="tag">{{ badge }}</span>
      <div class="grow"></div>

      <button type="button" class="find" @click="goSearch">
        <AppIcon name="search" />
        搜索影视、资源…
        <kbd>/</kbd>
      </button>

      <router-link to="/downloads" class="pill">
        <AppIcon name="down" />
        {{ ui.counters.downloadingCount }} 个下载中
        <i></i>
        <b>{{ formatSpeed(ui.counters.downloadSpeedBytes) }}</b>
      </router-link>

      <button
        type="button"
        class="icon"
        :title="theme.isLight ? '切换到深色' : '切换到浅色'"
        :aria-label="theme.isLight ? '切换到深色' : '切换到浅色'"
        @click="theme.toggle()"
      >
        <AppIcon :name="theme.isLight ? 'moon' : 'sun'" />
      </button>
    </header>

    <slot />
  </main>

  <nav class="mobile-nav" aria-label="底部导航">
    <router-link
      v-for="t in mobileTabs"
      :key="t.key"
      :to="t.to"
      :aria-current="activeKey === t.key ? 'page' : undefined"
    >
      <AppIcon :name="t.icon" />
      {{ t.label }}
    </router-link>
    <button
      type="button"
      aria-haspopup="dialog"
      :aria-current="isMoreActive ? 'true' : undefined"
      @click="openMore"
    >
      <AppIcon name="more" />
      更多
    </button>
  </nav>

  <dialog
    ref="moreDlgRef"
    class="mobile-more"
    aria-labelledby="mobileMoreHeading"
    @click="onMoreBackdropClick"
  >
    <div class="between">
      <h2 id="mobileMoreHeading">更多</h2>
      <button type="button" class="icon" aria-label="关闭" @click="closeMore">
        <AppIcon name="close" />
      </button>
    </div>
    <nav class="mobile-links" aria-label="更多页面">
      <router-link
        v-for="item in mobileMoreLinks"
        :key="item.key"
        :to="item.to"
        :aria-current="activeKey === item.key ? 'page' : undefined"
        @click="closeMore"
      >
        <AppIcon :name="item.icon" />
        {{ item.label }}
      </router-link>
    </nav>
    <button
      type="button"
      class="btn theme-btn"
      @click="closeMore(); theme.toggle()"
    >
      <AppIcon :name="theme.isLight ? 'moon' : 'sun'" />
      {{ theme.isLight ? '切换到深色' : '切换到浅色' }}
    </button>
  </dialog>
</template>
