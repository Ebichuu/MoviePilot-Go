<script setup lang="ts">
import { onMounted, ref } from 'vue'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiDelete, apiGet, apiPost, apiPut } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface WorkflowActionNode {
  id: string
  type: string
  name: string
  description?: string
  data?: Record<string, unknown>
  position?: Record<string, unknown>
  [key: string]: unknown
}

interface WorkflowFlowEdge {
  id: string
  source: string
  target: string
  [key: string]: unknown
}

interface WorkflowItem {
  id: number
  name: string
  description?: string
  timer?: string
  trigger_type?: string
  event_type?: string | null
  event_conditions?: Record<string, unknown>
  execution_config?: Record<string, unknown>
  state: string
  result?: string
  run_count?: number
  last_time?: string
  next_run?: string
  actions?: WorkflowActionNode[]
  flows?: WorkflowFlowEdge[]
}

interface WorkflowRun {
  id: number
  trigger: string
  status: string
  status_label: string
  started_at: string
  duration_ms: number
  error?: string
  steps: Array<{ id?: string; name: string; status: string; duration_ms?: number; error?: string }>
}

const toast = useToastStore()

const loading = ref(true)
const workflows = ref<WorkflowItem[]>([])
const availableActions = ref<Array<{ type: string; name: string }>>([])

// 编辑工作流弹窗（完整保留旧工作流的 actions.data / 重试 / 分支 flows / event_conditions / execution_config）
const editOpen = ref(false)
const scheduleKind = ref<'daily' | 'weekly' | 'interval' | 'cron'>('daily')
const dailyTime = ref('08:00')
const intervalHours = ref(6)
const editingOriginal = ref<WorkflowItem | null>(null)
const wfForm = ref<{
  id: number
  name: string
  description: string
  timer: string
  trigger_type: string
  steps: Array<WorkflowActionNode & { _dataText?: string }>
}>({
  id: 0,
  name: '',
  description: '',
  timer: '0 8 * * *',
  trigger_type: 'timer',
  steps: [{ id: 'step-1', type: 'FetchMediasAction', name: '获取媒体数据', data: {}, _dataText: '{}' }],
})

// 运行历史弹窗
const runsTarget = ref<WorkflowItem | null>(null)
const runs = ref<WorkflowRun[]>([])
const loadingRuns = ref(false)

function buildCron(): string {
  if (scheduleKind.value === 'daily') {
    const [h, m] = dailyTime.value.split(':')
    return `${Number(m) || 0} ${Number(h) || 8} * * *`
  }
  if (scheduleKind.value === 'weekly') {
    const [h, m] = dailyTime.value.split(':')
    return `${Number(m) || 0} ${Number(h) || 8} * * 1`
  }
  if (scheduleKind.value === 'interval') {
    return `0 */${Math.max(1, intervalHours.value)} * * *`
  }
  return wfForm.value.timer || '0 8 * * *'
}

async function loadWorkflows() {
  loading.value = true
  try {
    const [list, acts] = await Promise.allSettled([
      apiGet<WorkflowItem[]>('/workflow'),
      apiGet<Array<{ type: string; name: string }>>('/workflow/actions'),
    ])
    if (list.status === 'fulfilled' && Array.isArray(list.value)) workflows.value = list.value
    if (acts.status === 'fulfilled' && Array.isArray(acts.value)) availableActions.value = acts.value
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editingOriginal.value = null
  scheduleKind.value = 'daily'
  const firstAct = availableActions.value[0] || { type: 'FetchMediasAction', name: '获取媒体数据' }
  wfForm.value = {
    id: 0,
    name: '',
    description: '',
    timer: '0 8 * * *',
    trigger_type: 'timer',
    steps: [{ id: 'step-1', type: firstAct.type, name: firstAct.name, data: {}, _dataText: '{}' }],
  }
  editOpen.value = true
}

function openEdit(wf: WorkflowItem) {
  editingOriginal.value = JSON.parse(JSON.stringify(wf)) as WorkflowItem
  scheduleKind.value = 'cron'
  const clonedActions = (wf.actions && wf.actions.length > 0)
    ? wf.actions.map((a, i) => {
        const copy = JSON.parse(JSON.stringify(a)) as WorkflowActionNode
        return {
          ...copy,
          id: copy.id || `step-${i + 1}`,
          type: copy.type,
          name: copy.name || copy.type,
          _dataText: JSON.stringify(copy.data ?? {}, null, 2),
        }
      })
    : [{ id: 'step-1', type: availableActions.value[0]?.type || 'FetchMediasAction', name: '获取媒体数据', data: {}, _dataText: '{}' }]
  wfForm.value = {
    id: wf.id,
    name: wf.name,
    description: wf.description || '',
    timer: wf.timer || '0 8 * * *',
    trigger_type: wf.trigger_type || 'timer',
    steps: clonedActions,
  }
  editOpen.value = true
}

function addStep() {
  const act = availableActions.value[0] || { type: 'SendMessageAction', name: '发送消息' }
  wfForm.value.steps.push({
    id: `step-${Date.now().toString(36)}-${wfForm.value.steps.length + 1}`,
    type: act.type,
    name: act.name,
    data: {},
    _dataText: '{}',
  })
}

async function saveWorkflow() {
  if (!wfForm.value.name.trim()) {
    toast.show('请填写工作流名称')
    return
  }
  const timer = buildCron()

  // 解析并完整保留每个步骤的原始扩展字段（data / position / retry / continue_on_error 等）
  const actions: WorkflowActionNode[] = []
  for (const s of wfForm.value.steps) {
    const { _dataText, ...rest } = s
    let parsedData = rest.data
    if (typeof _dataText === 'string' && _dataText.trim() !== '') {
      try {
        const obj = JSON.parse(_dataText)
        if (obj && typeof obj === 'object') parsedData = obj
      } catch {
        toast.show(`步骤「${s.name || s.id}」的动作参数 JSON 格式无效`)
        return
      }
    }
    actions.push({
      ...rest,
      data: parsedData ?? {},
    })
  }

  // 保留原有分支连线 flows（含 sourceHandle / condition / 并行分支等），仅在新增或删除节点时增量补链
  const stepIdSet = new Set(actions.map((a) => a.id))
  const orig = editingOriginal.value
  let flows: WorkflowFlowEdge[] = []
  if (orig && Array.isArray(orig.flows) && orig.flows.length > 0) {
    flows = orig.flows.filter((f) => stepIdSet.has(f.source) && stepIdSet.has(f.target))
    const connected = new Set<string>()
    for (const f of flows) {
      connected.add(f.source)
      connected.add(f.target)
    }
    for (let i = 1; i < actions.length; i++) {
      const cur = actions[i]
      if (!connected.has(cur.id)) {
        flows.push({
          id: `flow-${actions[i - 1].id}-${cur.id}`,
          source: actions[i - 1].id,
          target: cur.id,
        })
        connected.add(cur.id)
      }
    }
  } else {
    flows = actions.slice(0, -1).map((s, i) => ({
      id: `flow-${i + 1}`,
      source: s.id,
      target: actions[i + 1].id,
    }))
  }

  const payload: Record<string, unknown> = {
    ...(orig
      ? {
          event_type: orig.event_type,
          event_conditions: orig.event_conditions,
          execution_config: orig.execution_config,
        }
      : {}),
    id: wfForm.value.id || undefined,
    name: wfForm.value.name.trim(),
    description: wfForm.value.description.trim(),
    timer,
    trigger_type: wfForm.value.trigger_type,
    actions,
    flows,
  }
  try {
    if (wfForm.value.id) {
      await apiPut(`/workflow/${wfForm.value.id}`, payload)
      toast.show('已更新工作流')
    } else {
      await apiPost('/workflow', payload)
      toast.show('已创建工作流')
    }
    editOpen.value = false
    await loadWorkflows()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存工作流失败')
  }
}

async function triggerAction(wf: WorkflowItem, action: 'run' | 'start' | 'pause' | 'reset') {
  try {
    await apiPost(`/workflow/${wf.id}/${action}`)
    const labels: Record<string, string> = { run: '已触发立即运行', start: '已启用', pause: '已暂停', reset: '已重置' }
    toast.show(`${wf.name}：${labels[action]}`)
    await loadWorkflows()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '操作失败')
  }
}

async function removeWorkflow(wf: WorkflowItem) {
  try {
    await apiDelete(`/workflow/${wf.id}`)
    toast.show(`已删除工作流：${wf.name}`)
    await loadWorkflows()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除失败')
  }
}

async function openRuns(wf: WorkflowItem) {
  runsTarget.value = wf
  loadingRuns.value = true
  runs.value = []
  try {
    const res = await apiGet<{ runs?: WorkflowRun[] }>(`/workflow/${wf.id}/runs`)
    runs.value = res?.runs || []
  } finally {
    loadingRuns.value = false
  }
}

function workflowStatusMeta(wf: WorkflowItem): { cls: string; label: string } {
  const st = (wf.state || '').toUpperCase()
  if (st === 'R') return { cls: 'blue', label: '运行中' }
  if (st === 'P') return { cls: 'sub', label: '已暂停' }
  if (st === 'F') {
    const res = (wf.result || '').toLowerCase()
    if (
      res.includes('telegram') ||
      res.includes('notification') ||
      res.includes('发送消息') ||
      res.includes('通知')
    ) {
      return { cls: 'gold', label: '已完成 · 通知未送达' }
    }
    return { cls: 'bad', label: '失败' }
  }
  return { cls: 'ok', label: '就绪' }
}

onMounted(loadWorkflows)
</script>

<template>
  <AppShell title="工作流" :badge="workflows.length">
    <div class="controls-bar">
      <small>编排定时或事件驱动任务。若仅 Telegram 通知发送失败，整条流程将记为「已完成 · 通知未送达」而不标红失败。</small>
      <button type="button" class="primary end" @click="openCreate">
        <AppIcon name="plus" />
        新建工作流
      </button>
    </div>

    <div v-if="loading" class="panel empty">正在加载工作流…</div>
    <div v-else-if="workflows.length === 0" class="panel empty">
      暂无工作流，点击右上角「新建工作流」创建自动任务。
    </div>

    <div v-else class="col">
      <article v-for="wf in workflows" :key="wf.id" class="panel wf-card">
        <div class="between wrap">
          <div>
            <div class="row" style="gap: 8px">
              <h3>{{ wf.name }}</h3>
              <span
                class="tag"
                :class="workflowStatusMeta(wf).cls"
              >
                {{ workflowStatusMeta(wf).label }}
              </span>
            </div>
            <small>{{ wf.description || `Cron: ${wf.timer || '手动触发'}` }}</small>
            <small v-if="wf.last_time">
              上次运行：{{ wf.last_time }} · 累计 {{ wf.run_count || 0 }} 次
              <template v-if="wf.result"> · {{ wf.result }}</template>
            </small>
          </div>
          <div class="row wrap" style="gap: 6px">
            <button type="button" class="primary" @click="triggerAction(wf, 'run')">立即运行</button>
            <button type="button" class="btn" @click="openRuns(wf)">运行历史</button>
            <button type="button" class="btn" @click="openEdit(wf)">编辑</button>
            <button
              type="button"
              class="btn"
              @click="triggerAction(wf, wf.state === 'P' ? 'start' : 'pause')"
            >
              {{ wf.state === 'P' ? '启用' : '暂停' }}
            </button>
            <button type="button" class="btn danger" @click="removeWorkflow(wf)">删除</button>
          </div>
        </div>
      </article>
    </div>

    <!-- 编辑工作流弹窗 -->
    <AppDialog :open="editOpen" :title="wfForm.id ? '编辑工作流' : '新建工作流'" wide @close="editOpen = false">
      <form class="col" @submit.prevent="saveWorkflow">
        <div class="field">
          <label for="wf-name">名称</label>
          <input id="wf-name" v-model="wfForm.name" required placeholder="例如：每日缺失剧集补搜" />
        </div>
        <div class="field">
          <label for="wf-desc">说明</label>
          <input id="wf-desc" v-model="wfForm.description" placeholder="说明工作流用途" />
        </div>
        <div class="row wrap">
          <div class="field grow">
            <label for="wf-sched">定时方式</label>
            <select id="wf-sched" v-model="scheduleKind">
              <option value="daily">每天</option>
              <option value="weekly">每周一</option>
              <option value="interval">固定间隔（小时）</option>
              <option value="cron">Cron 表达式</option>
            </select>
          </div>
          <div v-if="scheduleKind === 'daily' || scheduleKind === 'weekly'" class="field grow">
            <label for="wf-time">执行时间</label>
            <input id="wf-time" v-model="dailyTime" type="time" />
          </div>
          <div v-else-if="scheduleKind === 'interval'" class="field grow">
            <label for="wf-int">每几小时执行</label>
            <input id="wf-int" v-model.number="intervalHours" type="number" min="1" max="24" />
          </div>
          <div v-else class="field grow">
            <label for="wf-cron">Cron</label>
            <input id="wf-cron" v-model="wfForm.timer" placeholder="0 8 * * *" />
          </div>
        </div>

        <div>
          <div class="between" style="margin-bottom: 8px">
            <b>执行步骤 ({{ wfForm.steps.length }})</b>
            <button type="button" class="btn" @click="addStep">+ 添加步骤</button>
          </div>
          <div v-for="(s, idx) in wfForm.steps" :key="s.id" class="step-edit-box">
            <div class="row wrap" style="gap: 8px; margin-bottom: 6px">
              <span class="tag">{{ idx + 1 }}</span>
              <select v-if="availableActions.length > 0" v-model="s.type" aria-label="动作类型">
                <option v-if="!availableActions.some((a) => a.type === s.type)" :value="s.type">{{ s.type }}</option>
                <option v-for="a in availableActions" :key="a.type" :value="a.type">{{ a.name }} ({{ a.type }})</option>
              </select>
              <input v-model="s.name" class="grow" placeholder="步骤名称" />
              <button
                v-if="wfForm.steps.length > 1"
                type="button"
                class="btn danger"
                @click="wfForm.steps.splice(idx, 1)"
              >
                删
              </button>
            </div>
            <details>
              <summary style="cursor: pointer; font-size: 12px; color: var(--sub)">动作参数（JSON，保留原有分支/重试配置）</summary>
              <textarea v-model="s._dataText" rows="3" class="mono" style="width: 100%; margin-top: 6px; font-size: 12px"></textarea>
            </details>
          </div>
        </div>

        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="editOpen = false">取消</button>
          <button type="submit" class="primary">保存工作流</button>
        </div>
      </form>
    </AppDialog>

    <!-- 逐步运行历史弹窗 -->
    <AppDialog
      :open="Boolean(runsTarget)"
      :title="runsTarget ? `${runsTarget.name} · 运行历史` : '运行历史'"
      wide
      @close="runsTarget = null"
    >
      <div v-if="loadingRuns" class="empty">正在读取运行历史…</div>
      <div v-else-if="runs.length === 0" class="empty">暂无历史运行记录。</div>
      <div v-else class="col">
        <div v-for="r in runs" :key="r.id" class="run-box">
          <div class="between">
            <div class="row" style="gap: 8px">
              <span class="tag" :class="r.status === 'failed' ? 'bad' : 'ok'">
                {{ r.status_label || (r.status === 'failed' ? '失败' : '已完成') }}
              </span>
              <b>{{ r.started_at }}</b>
            </div>
            <small>{{ r.duration_ms }} ms · {{ r.trigger }}</small>
          </div>
          <div v-if="r.steps.length > 0" class="col" style="margin-top: 8px; gap: 4px">
            <div v-for="(st, i) in r.steps" :key="i" class="between" style="font-size: 13px">
              <span>{{ i + 1 }}. {{ st.name }}</span>
              <span :class="st.status === 'failed' ? 'bad' : st.status === 'warn' ? 'gold' : 'ok'">
                {{ st.error || (st.status === 'failed' ? '失败' : '成功') }}
                <template v-if="st.duration_ms"> ({{ st.duration_ms }} ms)</template>
              </span>
            </div>
          </div>
        </div>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.wf-card { padding: 16px 20px; }
.run-box { background: var(--raised); padding: 12px 14px; border-radius: 12px; }
.step-edit-box { background: var(--raised); padding: 10px 12px; border-radius: 10px; margin-bottom: 8px; }
</style>
