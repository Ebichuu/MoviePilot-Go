<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiGet, formatBytes, formatSpeed } from '@/api/client'

interface TodayPipeline {
  sites_ok: number
  sites_total: number
  sites_fault_first?: string
  subscribe_count: number
  downloading_count: number
  download_speed: number
  upload_speed: number
  today_arrived_episodes: number
  today_arrived_works: number
}

interface TodayArrival {
  id: number
  title: string
  year?: string
  type: string
  tmdbid?: number
  media_key?: string
  episodes?: string
  seasons?: string
  time: string
  quality?: string
  poster?: string
  backdrop?: string
}

interface TodayIssue {
  kind: string
  severity: string
  title: string
  summary: string
  count: number
  poster?: string
  action_label: string
  target_route: string
  target_params?: Record<string, string | number>
}

interface TodayDownloading {
  hash: string
  title: string
  downloader: string
  progress: number
  down_speed: number
  up_speed: number
  left_time: string
  size: number
  state: string
}

interface WeekDay {
  date: string
  day_num: number
  label: string
  is_today: boolean
  count: number
  items: Array<{ title: string; poster?: string; media_key?: string }>
}

interface TodayPayload {
  date: string
  pipeline: TodayPipeline
  arrivals: TodayArrival[]
  today_updates: TodayArrival[]
  week_days: WeekDay[]
  issues: TodayIssue[]
  downloading: TodayDownloading[]
}

const router = useRouter()
const loading = ref(true)
const activeTab = ref<0 | 1 | 2>(0)
const selectedTask = ref<TodayDownloading | null>(null)

const data = ref<TodayPayload>({
  date: '',
  pipeline: {
    sites_ok: 0,
    sites_total: 0,
    subscribe_count: 0,
    downloading_count: 0,
    download_speed: 0,
    upload_speed: 0,
    today_arrived_episodes: 0,
    today_arrived_works: 0,
  },
  arrivals: [],
  today_updates: [],
  week_days: [],
  issues: [],
  downloading: [],
})

const sitesFault = computed(() => data.value.pipeline.sites_total > data.value.pipeline.sites_ok)
const weeklyWorkCount = computed(() =>
  data.value.week_days.reduce((sum, d) => sum + (d.count || d.items?.length || 0), 0),
)

async function loadToday() {
  loading.value = true
  try {
    const res = await apiGet<TodayPayload>('/dashboard/today')
    if (res && typeof res === 'object') {
      data.value = { ...data.value, ...res }
    }
    // 同步本周日历数据保证与日历页一致
    if (data.value.week_days.length === 7) {
      const start = data.value.week_days[0].date
      const end = data.value.week_days[6].date
      try {
        const cal = await apiGet<{ days?: Array<{ date: string; items: Array<{ title: string; poster?: string; media_key?: string }> }> }>(
          '/subscribe/calendar',
          { start, end },
        )
        if (cal?.days) {
          const byDate = new Map(cal.days.map((d) => [d.date, d.items || []]))
          data.value.week_days = data.value.week_days.map((wd) => {
            const items = byDate.get(wd.date) || []
            return { ...wd, count: items.length, items }
          })
        }
      } catch {
        // calendar optional on first load
      }
    }
  } finally {
    loading.value = false
  }
}

function openMedia(item: { tmdbid?: number; media_key?: string; type?: string }) {
  const key = item.media_key || (item.tmdbid ? `tmdb:${item.tmdbid}` : '')
  if (key) {
    router.push({ path: `/media/${encodeURIComponent(key)}`, query: item.type ? { type: item.type } : undefined })
  } else {
    router.push('/history')
  }
}

function handleIssue(issue: TodayIssue) {
  const query: Record<string, string> = {}
  if (issue.target_params) {
    for (const [k, v] of Object.entries(issue.target_params)) {
      if (v !== undefined && v !== null && v !== '') query[k] = String(v)
    }
  }
  router.push({ path: issue.target_route || '/history', query })
}

onMounted(loadToday)
</script>

<template>
  <AppShell title="今天">
    <!-- 运行状态条 -->
    <div class="panel chain-bar" aria-label="运行状态">
      <button type="button" class="metric" @click="router.push('/sites')">
        站点
        <b :class="sitesFault ? 'bad' : 'ok'">
          {{ data.pipeline.sites_ok }}/{{ data.pipeline.sites_total }}
        </b>
      </button>
      <button type="button" class="metric" @click="router.push('/subscriptions')">
        订阅
        <b>{{ data.pipeline.subscribe_count }}</b>
      </button>
      <button type="button" class="metric" @click="router.push('/downloads')">
        下载中
        <b class="blue">{{ data.pipeline.downloading_count }}</b>
      </button>
      <button
        type="button"
        class="metric"
        @click="router.push({ path: '/history', query: { period: 'today', state: 'success' } })"
      >
        今日入库
        <b class="ok">{{ data.pipeline.today_arrived_episodes }} 集</b>
      </button>
    </div>

    <!-- 今日入库 -->
    <div class="sectionTitle">
      <h2>今日入库</h2>
      <span class="sub">
        {{ data.pipeline.today_arrived_works }} 部作品 · 新增 {{ data.pipeline.today_arrived_episodes }} 集
      </span>
      <router-link to="/history" class="link">
        整理记录
        <AppIcon name="right" />
      </router-link>
    </div>

    <div v-if="data.arrivals.length > 0" class="arrivals">
      <button
        v-for="(item, idx) in data.arrivals.slice(0, 3)"
        :key="item.id || idx"
        type="button"
        class="arrival panel"
        :class="{ hero: idx === 0 }"
        @click="openMedia(item)"
      >
        <PosterImg v-if="item.backdrop || item.poster" :src="item.backdrop || item.poster" :alt="item.title" kind="backdrop" />
        <PosterImg :src="item.poster" :alt="item.title" />
        <span class="grow">
          <strong>{{ item.title }}</strong>
          <small>
            {{ [item.seasons, item.episodes, item.quality || item.type].filter(Boolean).join(' · ') }}
          </small>
          <span class="stamp">
            <AppIcon name="ok" :size="15" />
            {{ item.time || '今日' }} 已入库
          </span>
        </span>
        <span v-if="idx === 0" class="detail-label">查看详情</span>
      </button>
    </div>
    <div v-else class="panel empty">
      {{ loading ? '正在加载今日入库动态…' : '今天还没有新入库的影视文件' }}
      <div>
        <button type="button" class="btn" @click="router.push('/discover')">浏览发现</button>
        <button type="button" class="primary" style="margin-left: 8px" @click="router.push('/search')">搜索资源</button>
      </div>
    </div>

    <!-- 主面板：左侧 待处理/今日更新/本周，右侧 正在下载 -->
    <div class="boards">
      <section class="panel cases">
        <div class="tabs" role="tablist">
          <button type="button" role="tab" :class="{ active: activeTab === 0 }" @click="activeTab = 0">
            待处理
            <span class="tag" :class="{ bad: data.issues.length > 0 }">{{ data.issues.length }}</span>
          </button>
          <button type="button" role="tab" :class="{ active: activeTab === 1 }" @click="activeTab = 1">
            今日更新
            <span class="tag">{{ data.today_updates.length }}</span>
          </button>
          <button type="button" role="tab" :class="{ active: activeTab === 2 }" @click="activeTab = 2">
            本周
            <span class="tag">{{ weeklyWorkCount }} 部</span>
          </button>
        </div>

        <div v-if="activeTab === 0">
          <div v-if="data.issues.length === 0" class="empty">
            当前没有需要处理的异常事项，所有链路运行正常。
          </div>
          <button
            v-for="(issue, idx) in data.issues"
            :key="issue.kind + idx"
            type="button"
            class="line"
            @click="handleIssue(issue)"
          >
            <PosterImg v-if="issue.poster" :src="issue.poster" :alt="issue.title" />
            <span v-else class="issue-badge">
              <AppIcon :name="issue.kind === 'site_timeout' ? 'globe' : issue.kind === 'download_error' ? 'down' : 'alert'" />
            </span>
            <span class="grow">
              <b class="clip bad">{{ issue.title }}</b>
              <small class="clip">{{ issue.summary }}</small>
            </span>
            <span class="mutebtn">{{ issue.action_label }}</span>
          </button>
        </div>

        <div v-else-if="activeTab === 1">
          <div v-if="data.today_updates.length === 0" class="empty">
            今日暂无更新剧集。
          </div>
          <button
            v-for="item in data.today_updates"
            :key="item.id"
            type="button"
            class="line"
            @click="openMedia(item)"
          >
            <PosterImg :src="item.poster" :alt="item.title" />
            <span class="grow">
              <b>{{ item.title }}</b>
              <small>{{ [item.seasons, item.episodes, item.type].filter(Boolean).join(' · ') }}</small>
            </span>
            <span class="ok">{{ item.time || '今日' }} 已入库</span>
          </button>
        </div>

        <div v-else class="days">
          <button
            v-for="day in data.week_days"
            :key="day.date"
            type="button"
            :class="{ on: day.is_today }"
            @click="router.push({ path: '/calendar', query: { date: day.date } })"
          >
            {{ day.label }}
            <b>{{ day.day_num }}</b>
            <PosterImg
              v-for="(it, idx) in (day.items || []).slice(0, 3)"
              :key="idx"
              :src="it.poster"
              :alt="it.title"
            />
            <small>{{ day.count }} 部</small>
          </button>
        </div>
      </section>

      <section class="panel dl-panel">
        <div class="title">
          <h2>
            正在下载
            <span class="tag blue">{{ data.downloading.length }}</span>
          </h2>
          <router-link to="/downloads" class="link">
            全部
            <AppIcon name="right" />
          </router-link>
        </div>

        <div v-if="data.downloading.length === 0" class="empty">
          当前没有正在下载的任务。
        </div>
        <button
          v-for="task in data.downloading"
          :key="task.hash"
          type="button"
          class="line"
          @click="selectedTask = task"
        >
          <span class="grow">
            <b class="clip">{{ task.title }}</b>
            <small>
              {{ formatSpeed(task.down_speed) }}　·　剩 {{ task.left_time || '计算中' }}　·　{{ task.downloader }}
            </small>
          </span>
          <span class="pct">{{ Math.round(task.progress) }}<span>%</span></span>
        </button>
      </section>
    </div>

    <AppDialog :open="Boolean(selectedTask)" title="下载详情" @close="selectedTask = null">
      <template v-if="selectedTask">
        <h3>{{ selectedTask.title }}</h3>
        <dl>
          <dt>进度与速度</dt>
          <dd class="blue">
            {{ Math.round(selectedTask.progress) }}%　·　↓ {{ formatSpeed(selectedTask.down_speed) }}　↑ {{ formatSpeed(selectedTask.up_speed) }}
          </dd>
          <dt>剩余时间</dt>
          <dd>{{ selectedTask.left_time || '未知' }}</dd>
          <dt>文件大小</dt>
          <dd>{{ formatBytes(selectedTask.size) }}</dd>
          <dt>下载器</dt>
          <dd>{{ selectedTask.downloader }}</dd>
          <dt>完成后</dt>
          <dd>自动识别并整理入库</dd>
        </dl>
        <div class="row">
          <button type="button" class="primary" @click="selectedTask = null; router.push('/downloads')">
            前往下载管理
          </button>
          <button type="button" class="btn" @click="selectedTask = null">关闭</button>
        </div>
      </template>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.chain-bar {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  padding: 4px;
  gap: 4px;
  border-radius: 12px;
}
.chain-bar button {
  border-radius: 8px;
  min-height: 44px;
  gap: 10px;
  color: var(--sub);
  white-space: nowrap;
}
.chain-bar button:hover {
  background: var(--raised);
  color: var(--accent);
}
.chain-bar b {
  font-size: 17px;
  color: var(--text);
}
.chain-bar b.ok { color: var(--ok); }
.chain-bar b.bad { color: var(--bad); }
.chain-bar b.blue { color: var(--sky); }

.arrivals {
  display: grid;
  grid-template-columns: 1.92fr 1fr;
  grid-template-rows: repeat(2, minmax(0, 1fr));
  min-height: clamp(276px, 33vh, 320px);
  gap: 14px;
}
.arrival {
  position: relative;
  isolation: isolate;
  overflow: hidden;
  align-items: center;
  justify-content: flex-start;
  padding: 18px 20px;
  gap: 17px;
  background: var(--card);
}
.arrival:hover { color: var(--text); }
.arrival:hover strong { color: var(--accent); }
.arrival :deep(.shot),
.arrival::after {
  position: absolute;
  inset: 0;
  z-index: -2;
  height: 100%;
  width: 100%;
  margin: 0;
  border-radius: 0;
  object-fit: cover;
}
.arrival:not(.hero) :deep(.shot) {
  width: 60%;
  left: auto;
  opacity: 0.45;
  object-position: 50% top;
}
.arrival::after {
  content: "";
  z-index: -1;
  background: linear-gradient(90deg, var(--card) 42%, var(--card) 56%, transparent 100%);
}
.arrival :deep(.poster) {
  width: 68px;
  border-radius: 8px;
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.25);
}
.arrival strong {
  display: block;
  font-size: 19px;
  line-height: 1.35;
}
.arrival small { margin: 6px 0 10px; }
.stamp {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--ok);
  font-size: 13px;
  font-weight: 600;
}
.hero {
  grid-row: span 2;
  padding: 24px 26px;
  align-items: flex-end;
  gap: 20px;
}
.hero::after {
  background: linear-gradient(
    0deg,
    rgba(var(--base), 1),
    rgba(var(--base), 0.94) 16%,
    rgba(var(--base), 0.76) 35%,
    rgba(var(--base), 0) 68%
  );
}
.hero :deep(.poster) {
  width: 78px;
  border: 1px solid rgba(255, 255, 255, 0.35);
}
.hero strong { font-size: 28px; }
.hero small { font-size: 14px; color: var(--text); }
.detail-label {
  margin-left: auto;
  border-radius: 9px;
  padding: 8px 13px;
  font-weight: 600;
  white-space: nowrap;
  background: var(--brand);
  color: var(--ink);
}

.boards {
  display: grid;
  grid-template-columns: minmax(0, 1.36fr) minmax(0, 1fr);
  gap: 18px;
  margin-top: 22px;
  align-items: start;
}
.boards > .panel {
  padding: 0 22px 10px;
  min-width: 0;
}
.dl-panel .title {
  height: 54px;
  border-bottom: 1px solid var(--line);
}
.dl-panel .title h2 {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 16px;
}

.days {
  display: grid;
  grid-template-columns: repeat(7, minmax(0, 1fr));
  gap: 6px;
  padding: 15px 0;
}
.days button {
  flex-direction: column;
  padding: 9px 4px;
  justify-content: flex-start;
  border-radius: 10px;
  gap: 5px;
  font-size: 13px;
}
.days button:hover { background: var(--raised); }
.days button.on { background: var(--pressed); color: var(--accent); }
.days :deep(.poster) { width: 36px; max-width: 100%; }
.days b { font-size: 16px; }
.days small { font-size: 12px; }

@media (max-width: 960px) {
  .boards { grid-template-columns: 1fr; }
  .arrivals { grid-template-columns: 1fr; grid-template-rows: auto; min-height: 0; }
  .hero { grid-row: auto; min-height: 200px; }
}
@media (max-width: 740px) {
  .chain-bar button { flex-direction: column; gap: 2px; font-size: 12px; min-height: 52px; }
  .chain-bar b { font-size: 15px; }
  .hero strong { font-size: 21px; }
  .boards > .panel { padding-inline: 12px; }
}
</style>
