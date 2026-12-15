<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiDelete, apiGet, apiPost, apiPut } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface SiteRecord {
  id: number
  name: string
  domain: string
  url: string
  pri?: number
  rss?: string
  cookie?: string
  ua?: string
  proxy?: number
  is_active: boolean
  timeout?: number
  limit_interval?: number
}

interface SiteStat {
  domain: string
  success: number
  fail: number
  seconds: number
  lst_state: number
  lst_mod_date?: string
}

interface SiteCheck {
  checked_at: string
  success: boolean
  latency_ms: number
  message: string
}

const route = useRoute()
const router = useRouter()
const toast = useToastStore()

const loading = ref(true)
const sites = ref<SiteRecord[]>([])
const statsByDomain = ref<Record<string, SiteStat>>({})
const selectedId = ref<number | null>(null)
const checks = ref<SiteCheck[]>([])
const testing = ref(false)
const keyword = ref('')

// 添加/编辑站点弹窗
const formOpen = ref(false)
const editing = ref(false)
const siteForm = ref({
  id: 0,
  name: '',
  url: '',
  domain: '',
  rss: '',
  cookie: '',
  ua: '',
  pri: 1,
  timeout: 15,
  proxy: false,
  is_active: true,
})
const deleteOpen = ref(false)

function siteIsFault(s: SiteRecord): boolean {
  const st = statsByDomain.value[(s.domain || '').toLowerCase()]
  return Boolean(st && st.lst_state === 1)
}

const sortedSites = computed(() => {
  const q = keyword.value.trim().toLowerCase()
  const filtered = sites.value.filter(
    (s) => !q || `${s.name} ${s.domain} ${s.url}`.toLowerCase().includes(q),
  )
  // 异常优先排序
  return [...filtered].sort((a, b) => {
    const fa = siteIsFault(a) ? 0 : 1
    const fb = siteIsFault(b) ? 0 : 1
    if (fa !== fb) return fa - fb
    return (a.pri || 99) - (b.pri || 99)
  })
})

const selectedSite = computed(() => sites.value.find((s) => s.id === selectedId.value) || null)

async function loadSites() {
  loading.value = true
  try {
    const [list, stats] = await Promise.allSettled([
      apiGet<SiteRecord[]>('/site'),
      apiGet<SiteStat[]>('/site/statistic'),
    ])
    if (list.status === 'fulfilled' && Array.isArray(list.value)) {
      sites.value = list.value
    }
    if (stats.status === 'fulfilled' && Array.isArray(stats.value)) {
      const m: Record<string, SiteStat> = {}
      for (const st of stats.value) {
        if (st.domain) m[st.domain.toLowerCase()] = st
      }
      statsByDomain.value = m
    }
    const qSite = String(route.query.site || '').toLowerCase()
    const matchByQuery = qSite
      ? sites.value.find((s) => s.name.toLowerCase().includes(qSite) || s.domain.toLowerCase().includes(qSite))
      : null
    if (matchByQuery) selectedId.value = matchByQuery.id
    else if (!selectedId.value || !sites.value.some((s) => s.id === selectedId.value)) {
      selectedId.value = sortedSites.value[0]?.id ?? null
    }
  } finally {
    loading.value = false
  }
}

async function loadChecks(siteId: number) {
  try {
    const res = await apiGet<{ checks?: SiteCheck[] }>(`/site/${siteId}/checks`)
    checks.value = res?.checks || []
  } catch {
    checks.value = []
  }
}

watch(
  selectedId,
  (id) => {
    if (id) loadChecks(id)
  },
  { immediate: true },
)

async function testSelectedSite() {
  if (!selectedSite.value || testing.value) return
  testing.value = true
  try {
    const res = await apiGet<{ status?: string; latency_ms?: number }>(`/site/test/${selectedSite.value.id}`, undefined, {
      rawEnvelope: true,
    })
    const env = res as unknown as { success?: boolean; message?: string; data?: { latency_ms?: number } }
    toast.show(
      env.success
        ? `连接成功（${env.data?.latency_ms ?? 0} ms）`
        : env.message || '连接测试失败',
    )
    await Promise.all([loadSites(), loadChecks(selectedSite.value.id)])
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '测试失败')
  } finally {
    testing.value = false
  }
}

function openAdd() {
  editing.value = false
  siteForm.value = {
    id: 0,
    name: '',
    url: '',
    domain: '',
    rss: '',
    cookie: '',
    ua: '',
    pri: 1,
    timeout: 15,
    proxy: false,
    is_active: true,
  }
  formOpen.value = true
}

function openEdit(s: SiteRecord) {
  editing.value = true
  siteForm.value = {
    id: s.id,
    name: s.name,
    url: s.url,
    domain: s.domain,
    rss: s.rss || '',
    cookie: s.cookie || '',
    ua: s.ua || '',
    pri: s.pri || 1,
    timeout: s.timeout || 15,
    proxy: Boolean(s.proxy),
    is_active: s.is_active,
  }
  formOpen.value = true
}

async function saveSite() {
  try {
    const payload = {
      ...siteForm.value,
      proxy: siteForm.value.proxy ? 1 : 0,
    }
    if (editing.value) {
      await apiPut('/site', payload)
      toast.show('已保存站点配置')
    } else {
      await apiPost('/site', payload)
      toast.show('已添加站点')
    }
    formOpen.value = false
    await loadSites()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存站点失败')
  }
}

async function confirmDeleteSite() {
  if (!selectedSite.value) return
  try {
    await apiDelete(`/site/${selectedSite.value.id}`)
    toast.show(`已删除站点 ${selectedSite.value.name}`)
    deleteOpen.value = false
    await loadSites()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除失败')
  }
}

onMounted(loadSites)
</script>

<template>
  <AppShell title="站点" :badge="sites.length">
    <div class="controls-bar">
      <input v-model="keyword" type="search" placeholder="筛选站点名称或域名…" style="width: min(280px, 100%)" />
      <div class="end row">
        <button type="button" class="primary" @click="openAdd">
          <AppIcon name="plus" />
          添加站点
        </button>
      </div>
    </div>

    <div v-if="loading" class="panel empty">正在加载站点列表…</div>
    <div v-else-if="sites.length === 0" class="panel empty">
      暂未配置任何 PT/BT 站点。点击右上角「添加站点」开始配置。
    </div>

    <div v-else class="split-grid">
      <section class="panel list-pane">
        <button
          v-for="s in sortedSites"
          :key="s.id"
          type="button"
          class="line"
          :class="{ on: selectedId === s.id }"
          @click="selectedId = s.id"
        >
          <span class="grow">
            <b class="clip">{{ s.name }}</b>
            <small class="clip">{{ s.domain }}</small>
          </span>
          <span class="tag" :class="!s.is_active ? 'sub' : siteIsFault(s) ? 'bad' : 'ok'">
            {{ !s.is_active ? '已停用' : siteIsFault(s) ? '异常' : '正常' }}
          </span>
        </button>
      </section>

      <section v-if="selectedSite" class="panel detail-pane">
        <div class="between wrap">
          <div>
            <h2>{{ selectedSite.name }}</h2>
            <small>{{ selectedSite.url || selectedSite.domain }}</small>
          </div>
          <div class="row wrap">
            <button
              type="button"
              class="primary"
              @click="router.push(`/sites/${selectedSite.id}/resources`)"
            >
              浏览站点资源
            </button>
            <button type="button" class="btn" :disabled="testing" @click="testSelectedSite">
              {{ testing ? '测试中…' : '测试连通性' }}
            </button>
            <button type="button" class="btn" @click="openEdit(selectedSite)">编辑</button>
            <button type="button" class="btn danger" @click="deleteOpen = true">删除</button>
          </div>
        </div>

        <dl style="margin-top: 18px">
          <dt>状态</dt>
          <dd :class="!selectedSite.is_active ? 'sub' : siteIsFault(selectedSite) ? 'bad' : 'ok'">
            {{ !selectedSite.is_active ? '已停用' : siteIsFault(selectedSite) ? '最近检测异常' : '连接正常' }}
          </dd>
          <dt>优先级</dt>
          <dd>{{ selectedSite.pri || 1 }}</dd>
          <dt>超时限制</dt>
          <dd>{{ selectedSite.timeout || 15 }} 秒</dd>
          <dt>RSS 地址</dt>
          <dd>{{ selectedSite.rss ? '已配置' : '未配置' }}</dd>
          <dt>网络代理</dt>
          <dd>{{ selectedSite.proxy ? '启用代理' : '直连' }}</dd>
        </dl>

        <h3 style="margin: 18px 0 8px">最近检查记录</h3>
        <div v-if="checks.length === 0" class="empty">暂无本次运行期间的连通性检查记录，可点击上方「测试连通性」。</div>
        <div v-else>
          <div v-for="(c, idx) in checks" :key="idx" class="line">
            <span class="tag" :class="c.success ? 'ok' : 'bad'">{{ c.success ? '成功' : '失败' }}</span>
            <span class="grow">{{ c.message || (c.success ? '连接正常' : '连接异常') }}</span>
            <span class="sub">{{ c.latency_ms }} ms</span>
            <small>{{ c.checked_at }}</small>
          </div>
        </div>
      </section>
    </div>

    <AppDialog :open="formOpen" :title="editing ? '编辑站点' : '添加站点'" @close="formOpen = false">
      <form class="col" @submit.prevent="saveSite">
        <div class="field">
          <label for="st-name">站点名称</label>
          <input id="st-name" v-model="siteForm.name" required placeholder="例如：M-Team" />
        </div>
        <div class="field">
          <label for="st-url">站点地址</label>
          <input id="st-url" v-model="siteForm.url" required placeholder="https://example.com" />
        </div>
        <div class="field">
          <label for="st-cookie">Cookie 凭据</label>
          <textarea id="st-cookie" v-model="siteForm.cookie" rows="3" placeholder="粘贴站点 Cookie"></textarea>
        </div>
        <div class="field">
          <label for="st-rss">RSS 订阅地址（可选）</label>
          <input id="st-rss" v-model="siteForm.rss" placeholder="https://.../torrentrss.php?..." />
        </div>
        <div class="row">
          <div class="field grow">
            <label for="st-pri">优先级</label>
            <input id="st-pri" v-model.number="siteForm.pri" type="number" min="1" />
          </div>
          <div class="field grow">
            <label for="st-to">超时（秒）</label>
            <input id="st-to" v-model.number="siteForm.timeout" type="number" min="3" max="60" />
          </div>
        </div>
        <label class="check">
          <input v-model="siteForm.proxy" type="checkbox" />
          通过网络代理访问此站点
        </label>
        <label class="check">
          <input v-model="siteForm.is_active" type="checkbox" />
          启用站点
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="formOpen = false">取消</button>
          <button type="submit" class="primary">保存</button>
        </div>
      </form>
    </AppDialog>

    <AppDialog :open="deleteOpen" title="删除站点" @close="deleteOpen = false">
      <p style="margin-bottom: 16px; color: var(--sub)">
        确定删除站点 <b style="color: var(--text)">{{ selectedSite?.name }}</b> 吗？
      </p>
      <div class="between">
        <button type="button" class="btn" @click="deleteOpen = false">取消</button>
        <button type="button" class="btn danger" @click="confirmDeleteSite">确认删除</button>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.list-pane { padding: 12px 16px; max-height: calc(100dvh - 170px); overflow: auto; }
.detail-pane { padding: 22px; }
</style>
