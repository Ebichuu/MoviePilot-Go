<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiGet, apiPost, formatSpeed, getToken } from '@/api/client'
import { useUIStore } from '@/stores/ui'
import { useToastStore } from '@/stores/toast'

interface MetricPoint {
  time: string
  cpu_percent: number
  mem_mb: number
  mem_percent: number
  down_bps: number
  up_bps: number
}

interface DoctorCheck {
  id?: string
  title?: string
  name?: string
  status: string
  message?: string
  latency_ms?: number
}

interface ScheduleTask {
  id: string
  name: string
  provider?: string
  status?: string
  next_run?: string
  last_run_at?: string
}

const ui = useUIStore()
const toast = useToastStore()

const cpuCores = ref(0)
const goroutines = ref(0)
const uptimeSec = ref(0)
const points = ref<MetricPoint[]>([])
const doctorChecks = ref<DoctorCheck[]>([])
const schedules = ref<ScheduleTask[]>([])
const latestVersion = ref('')
const updateModalOpen = ref(false)

// 实时日志（SSE）
const logLines = ref<string[]>([])
const logPaused = ref(false)
const logFilter = ref('')
const logLevel = ref('')
let logES: EventSource | null = null
let metricsTimer: ReturnType<typeof setInterval> | null = null

function sparklinePoints(values: number[], maxVal?: number): string {
  if (values.length === 0) return '0,44 220,44'
  const ceiling = Math.max(maxVal || 1, ...values, 1)
  return values
    .map((v, i) => {
      const x = values.length === 1 ? 220 : (i / (values.length - 1)) * 220
      const y = 44 - Math.min(1, v / ceiling) * 38
      return `${x.toFixed(1)},${y.toFixed(1)}`
    })
    .join(' ')
}

const cpuLine = computed(() => sparklinePoints(points.value.map((p) => p.cpu_percent), 100))
const memLine = computed(() => sparklinePoints(points.value.map((p) => p.mem_mb)))
const netLine = computed(() => sparklinePoints(points.value.map((p) => p.down_bps + p.up_bps)))
const latestPoint = computed(() => points.value[points.value.length - 1] || null)

const filteredLogs = computed(() => {
  const kw = logFilter.value.trim().toLowerCase()
  const lv = logLevel.value.toUpperCase()
  return logLines.value.filter((l) => {
    if (lv && !l.toUpperCase().includes(lv)) return false
    if (kw && !l.toLowerCase().includes(kw)) return false
    return true
  })
})

const uptimeLabel = computed(() => {
  const s = uptimeSec.value
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  return d > 0 ? `${d} 天 ${h} 小时` : `${h} 小时 ${m} 分钟`
})

function compareSemver(a: string, b: string): number {
  const pa = a.replace(/^v/i, '').split('.').map((n) => parseInt(n, 10) || 0)
  const pb = b.replace(/^v/i, '').split('.').map((n) => parseInt(n, 10) || 0)
  for (let i = 0; i < 3; i++) {
    const diff = (pa[i] || 0) - (pb[i] || 0)
    if (diff !== 0) return diff
  }
  return 0
}

const latestVersionDisplay = computed(() => {
  const cur = ui.meta.version || ''
  const lat = latestVersion.value || ''
  if (!lat) return cur || '已是最新'
  if (cur && compareSemver(cur, lat) >= 0) return `${cur}（已是最新）`
  return lat
})

function doctorStatusLabel(status: string): string {
  switch ((status || '').toLowerCase()) {
    case 'ok':
    case 'pass':
      return '正常'
    case 'warn':
    case 'warning':
      return '警告'
    default:
      return '异常'
  }
}

async function loadMetrics() {
  try {
    const res = await apiGet<{
      cpu_cores: number
      goroutines: number
      uptime_seconds: number
      points: MetricPoint[]
    }>('/dashboard/metrics/history')
    if (res) {
      cpuCores.value = res.cpu_cores || 0
      goroutines.value = res.goroutines || 0
      uptimeSec.value = res.uptime_seconds || 0
      points.value = res.points || []
    }
  } catch {
    // ignore
  }
}

async function loadSystemData() {
  const [doc, sched, vers] = await Promise.allSettled([
    apiGet<{ checks?: DoctorCheck[] }>('/system/doctor'),
    apiGet<ScheduleTask[]>('/dashboard/schedule'),
    apiGet<{ latest?: string; version?: string }>('/system/versions'),
  ])
  if (doc.status === 'fulfilled' && Array.isArray(doc.value?.checks)) {
    doctorChecks.value = doc.value.checks
  }
  if (sched.status === 'fulfilled' && Array.isArray(sched.value)) {
    schedules.value = sched.value
  }
  if (vers.status === 'fulfilled' && vers.value) {
    if (Array.isArray(vers.value) && vers.value[0]?.tag_name) {
      latestVersion.value = String(vers.value[0].tag_name)
    } else {
      latestVersion.value = vers.value.latest || vers.value.version || ui.meta.version
    }
  }
}

async function runJob(job: ScheduleTask) {
  try {
    await apiPost('/system/runscheduler', undefined, { query: { jobid: job.id } })
    toast.show(`已触发定时任务：${job.name}`)
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '触发失败')
  }
}

function connectLogStream() {
  disconnectLogStream()
  const token = getToken()
  const q = token ? `?token=${encodeURIComponent(token)}` : ''
  const es = new EventSource(`/api/v1/system/logging${q}`)
  logES = es
  es.onmessage = (ev) => {
    if (logPaused.value) return
    if (ev.data) {
      logLines.value.push(ev.data)
      if (logLines.value.length > 500) {
        logLines.value.splice(0, logLines.value.length - 500)
      }
    }
  }
  es.onerror = () => {
    // 浏览器原生 EventSource 会自动退避重连
  }
}

function disconnectLogStream() {
  if (logES) {
    logES.close()
    logES = null
  }
}

function downloadLogs() {
  const blob = new Blob([filteredLogs.value.join('\n')], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `moviepilot-go-${new Date().toISOString().slice(0, 10)}.log`
  a.click()
  URL.revokeObjectURL(url)
}

onMounted(async () => {
  await Promise.all([ui.loadUIMeta(), loadMetrics(), loadSystemData()])
  metricsTimer = setInterval(loadMetrics, 6000)
  connectLogStream()
})

onBeforeUnmount(() => {
  if (metricsTimer) clearInterval(metricsTimer)
  disconnectLogStream()
})
</script>

<template>
  <AppShell title="系统">
    <!-- 资源曲线（原生 SVG Sparkline，零外部图表库） -->
    <div class="metrics-grid">
      <div class="panel metric-card">
        <div class="between">
          <small>CPU / 协程</small>
          <b>{{ latestPoint ? `${latestPoint.cpu_percent.toFixed(1)}%` : '--' }}</b>
        </div>
        <svg viewBox="0 0 220 48" class="spark">
          <polyline fill="none" stroke="var(--brand)" stroke-width="2" :points="cpuLine" />
        </svg>
        <small>{{ cpuCores }} 核 · {{ goroutines }} 协程</small>
      </div>

      <div class="panel metric-card">
        <div class="between">
          <small>内存占用</small>
          <b>{{ latestPoint ? `${latestPoint.mem_mb.toFixed(1)} MB` : '--' }}</b>
        </div>
        <svg viewBox="0 0 220 48" class="spark">
          <polyline fill="none" stroke="var(--ok)" stroke-width="2" :points="memLine" />
        </svg>
        <small>已运行 {{ uptimeLabel }}</small>
      </div>

      <div class="panel metric-card">
        <div class="between">
          <small>下载 / 上传速率</small>
          <b class="blue">{{ latestPoint ? formatSpeed(latestPoint.down_bps) : '0 B/s' }}</b>
        </div>
        <svg viewBox="0 0 220 48" class="spark">
          <polyline fill="none" stroke="var(--sky)" stroke-width="2" :points="netLine" />
        </svg>
        <small>上传 {{ latestPoint ? formatSpeed(latestPoint.up_bps) : '0 B/s' }}</small>
      </div>
    </div>

    <div class="sys-grid">
      <!-- 服务健康与版本 -->
      <section class="panel pad-box">
        <div class="between" style="margin-bottom: 12px">
          <h3>版本与更新</h3>
          <button type="button" class="mutebtn" @click="updateModalOpen = true">查看更新方法</button>
        </div>
        <dl>
          <dt>当前版本</dt>
          <dd><b>{{ ui.meta.version }}</b></dd>
          <dt>最新版本</dt>
          <dd>{{ latestVersionDisplay }}</dd>
        </dl>

        <h3 style="margin: 18px 0 10px">服务连接检查</h3>
        <div v-if="doctorChecks.length === 0" class="empty">暂无诊断检查项</div>
        <div v-for="(c, idx) in doctorChecks" :key="idx" class="line">
          <span class="grow">
            <b>{{ c.title || c.name || c.id }}</b>
            <small>{{ c.message || doctorStatusLabel(c.status) }}</small>
          </span>
          <span v-if="c.latency_ms !== undefined" class="sub">{{ c.latency_ms }} ms</span>
          <span
            class="tag"
            :class="c.status === 'ok' || c.status === 'pass' ? 'ok' : c.status === 'warn' ? 'gold' : 'bad'"
          >
            {{ doctorStatusLabel(c.status) }}
          </span>
        </div>
      </section>

      <!-- 定时任务 -->
      <section class="panel pad-box">
        <h3 style="margin-bottom: 12px">定时任务 ({{ schedules.length }})</h3>
        <div v-if="schedules.length === 0" class="empty">暂无已注册的后台定时任务。</div>
        <div v-for="j in schedules" :key="j.id" class="line">
          <span class="grow">
            <b>{{ j.name }}</b>
            <small>下次执行：{{ j.next_run || '按计划' }}</small>
          </span>
          <button type="button" class="btn" @click="runJob(j)">立即执行</button>
        </div>
      </section>
    </div>

    <!-- 实时日志 -->
    <section class="panel pad-box" style="margin-top: 18px">
      <div class="between wrap" style="margin-bottom: 12px">
        <h3>实时日志</h3>
        <div class="row wrap" style="gap: 8px">
          <select v-model="logLevel" aria-label="日志级别">
            <option value="">全部级别</option>
            <option value="ERROR">ERROR</option>
            <option value="WARN">WARN</option>
            <option value="INFO">INFO</option>
          </select>
          <input v-model="logFilter" type="search" placeholder="过滤关键字…" />
          <button type="button" class="btn" @click="logPaused = !logPaused">
            {{ logPaused ? '继续滚动' : '暂停' }}
          </button>
          <button type="button" class="btn" @click="downloadLogs">
            <AppIcon name="down" :size="15" />
            导出日志
          </button>
        </div>
      </div>
      <pre class="live-log">{{ filteredLogs.length ? filteredLogs.join('\n') : '等待实时日志流输出…' }}</pre>
    </section>

    <!-- 更新方法弹窗（如实展示 docker compose 命令，不做假的一键更新） -->
    <AppDialog :open="updateModalOpen" title="查看更新方法" @close="updateModalOpen = false">
      <div class="col">
        <p style="color: var(--sub)">
          MoviePilot-Go 运行于只读 Distroless 容器内，不支持容器内自更新二进制。请通过 Docker Compose 拉取最新镜像并重建容器：
        </p>
        <pre class="cmd-box">docker compose pull
docker compose up -d</pre>
        <small>升级前建议在备份目录做好数据库快照，配置文件与媒体目录挂载卷将自动保留。</small>
        <div class="between" style="margin-top: 10px">
          <span class="sub">当前版本：{{ ui.meta.version }}</span>
          <button type="button" class="primary" @click="updateModalOpen = false">我知道了</button>
        </div>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.metrics-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
  margin-bottom: 18px;
}
.metric-card { padding: 16px 18px; display: flex; flex-direction: column; gap: 8px; }
.spark { width: 100%; height: 48px; }
.sys-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
  align-items: start;
}
.pad-box { padding: 18px 22px; }
.live-log {
  background: var(--raised);
  padding: 14px;
  border-radius: 12px;
  max-height: 360px;
  overflow: auto;
  font-size: 12px;
  line-height: 1.6;
  white-space: pre-wrap;
}
.cmd-box {
  background: var(--raised);
  padding: 12px 14px;
  border-radius: 10px;
  font-size: 13px;
}
@media (max-width: 900px) {
  .metrics-grid, .sys-grid { grid-template-columns: 1fr; }
}
</style>
