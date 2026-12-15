<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import PosterImg from '@/components/PosterImg.vue'
import EpisodeGrid, { type EpisodeCell } from '@/components/EpisodeGrid.vue'
import { apiDelete, apiGet, apiPost, apiPut } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface SubscriptionItem {
  id: number
  name: string
  year?: string
  type: string
  tmdbid?: number
  doubanid?: string
  bangumiid?: number
  season?: number
  poster?: string
  backdrop?: string
  state: string
  total_episode?: number
  start_episode?: number
  lack_episode?: number
  best_version?: number
  quality?: string
  resolution?: string
  effect?: string
  include?: string
  exclude?: string
  filter_groups?: string[]
  sites?: number[]
  downloader?: string
  save_path?: string
  version_name?: string
  last_update?: string
  media_category?: string
}

const route = useRoute()
const router = useRouter()
const toast = useToastStore()

const loading = ref(true)
const subs = ref<SubscriptionItem[]>([])
const selectedId = ref<number | null>(null)
const keyword = ref('')
const typeFilter = ref('全部')
const episodes = ref<EpisodeCell[]>([])
const nextAirAt = ref('')
const loadingEpisodes = ref(false)
const selectedEp = ref<EpisodeCell | null>(null)

// 编辑/新增版本弹窗
const editOpen = ref(false)
const isNewVersion = ref(false)
const editForm = ref({
  id: 0,
  name: '',
  year: '',
  type: '电视剧',
  tmdbid: 0,
  season: 1,
  version_name: '',
  quality: '',
  resolution: '',
  include: '',
  exclude: '',
  best_version: false,
  save_path: '',
  downloader: '',
})

const deleteConfirmOpen = ref(false)

function groupKey(s: SubscriptionItem): string {
  const st = (s.state || '').toUpperCase()
  if (st === 'S') return '已暂停'
  if (st === 'C') return '已完成'
  if ((s.lack_episode || 0) > 0 && st === 'R') return '需要处理'
  if (s.best_version) return '等待更好版本'
  if ((s.total_episode || 0) === 0) return '等待上映 / 开播'
  return '追更中'
}

const groupOrder = ['需要处理', '追更中', '等待上映 / 开播', '等待更好版本', '已暂停', '已完成']

const filteredSubs = computed(() => {
  const q = keyword.value.trim().toLowerCase()
  return subs.value.filter((s) => {
    if (typeFilter.value !== '全部') {
      if (typeFilter.value === '动画') {
        const isAnime = (s.media_category || '').includes('动') || Boolean(s.bangumiid)
        if (!isAnime) return false
      } else if (s.type !== typeFilter.value) {
        return false
      }
    }
    if (!q) return true
    return `${s.name} ${s.year || ''} ${s.version_name || ''} ${s.resolution || ''}`.toLowerCase().includes(q)
  })
})

const groupedSubs = computed(() => {
  const map = new Map<string, SubscriptionItem[]>()
  for (const g of groupOrder) map.set(g, [])
  for (const s of filteredSubs.value) {
    const g = groupKey(s)
    if (!map.has(g)) map.set(g, [])
    map.get(g)!.push(s)
  }
  return Array.from(map.entries()).filter(([, items]) => items.length > 0)
})

const selectedSub = computed(() => subs.value.find((s) => s.id === selectedId.value) || null)

async function loadSubscriptions() {
  loading.value = true
  try {
    const list = await apiGet<SubscriptionItem[]>('/subscribe')
    subs.value = Array.isArray(list) ? list : []
    const qId = Number(route.query.id)
    if (qId && subs.value.some((s) => s.id === qId)) {
      selectedId.value = qId
    } else if (!selectedId.value || !subs.value.some((s) => s.id === selectedId.value)) {
      selectedId.value = groupedSubs.value[0]?.[1]?.[0]?.id ?? subs.value[0]?.id ?? null
    }
  } finally {
    loading.value = false
  }
}

async function loadEpisodes(sub: SubscriptionItem) {
  loadingEpisodes.value = true
  episodes.value = []
  nextAirAt.value = ''
  selectedEp.value = null
  try {
    const res = await apiGet<{
      episodes?: Record<
        string,
        {
          title?: string
          air_date?: string
          status?: 'have' | 'loading' | 'lack' | 'later'
          library?: Array<{ file_path?: string }>
          download?: Array<{ file_path?: string }>
        }
      >
      next_air_at?: string
    }>(`/subscribe/files/${sub.id}`)
    nextAirAt.value = res?.next_air_at || ''
    const epMap = res?.episodes || {}
    const cells: EpisodeCell[] = Object.entries(epMap)
      .map(([numStr, info]) => {
        const epNum = Number(numStr)
        const status: EpisodeCell['status'] =
          info.status ||
          (info.library && info.library.length > 0
            ? 'have'
            : info.download && info.download.length > 0
              ? 'loading'
              : 'lack')
        return {
          episode: epNum,
          status,
          title: info.title,
          air_date: info.air_date,
          file_path: info.library?.[0]?.file_path || info.download?.[0]?.file_path,
        }
      })
      .filter((x) => !Number.isNaN(x.episode))
      .sort((a, b) => a.episode - b.episode)
    episodes.value = cells
  } catch {
    episodes.value = []
  } finally {
    loadingEpisodes.value = false
  }
}

watch(
  selectedSub,
  (sub) => {
    if (sub) loadEpisodes(sub)
  },
  { immediate: true },
)

async function togglePause(sub: SubscriptionItem) {
  const nextState = sub.state === 'S' ? 'R' : 'S'
  try {
    await apiPut(`/subscribe/status/${sub.id}`, undefined, { query: { state: nextState } })
    sub.state = nextState
    toast.show(nextState === 'S' ? '已暂停订阅' : '已恢复订阅')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '操作失败')
  }
}

async function triggerSearch(sub: SubscriptionItem) {
  try {
    await apiGet(`/subscribe/search/${sub.id}`)
    toast.show(`已触发「${sub.name}」立即补搜`)
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '触发补搜失败')
  }
}

async function resetSub(sub: SubscriptionItem) {
  try {
    await apiGet(`/subscribe/reset/${sub.id}`)
    toast.show('已重置订阅状态')
    await loadSubscriptions()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '重置失败')
  }
}

function openEdit(sub: SubscriptionItem, createNewVersion = false) {
  isNewVersion.value = createNewVersion
  editForm.value = {
    id: createNewVersion ? 0 : sub.id,
    name: sub.name,
    year: sub.year || '',
    type: sub.type || '电视剧',
    tmdbid: sub.tmdbid || 0,
    season: sub.season || 1,
    version_name: createNewVersion ? '4K 收藏版' : sub.version_name || '',
    quality: sub.quality || '',
    resolution: createNewVersion ? '2160p' : sub.resolution || '',
    include: sub.include || '',
    exclude: sub.exclude || '',
    best_version: Boolean(sub.best_version),
    save_path: sub.save_path || '',
    downloader: sub.downloader || '',
  }
  editOpen.value = true
}

async function saveEdit() {
  try {
    const payload = {
      ...editForm.value,
      best_version: editForm.value.best_version ? 1 : 0,
    }
    if (isNewVersion.value) {
      await apiPost('/subscribe', payload)
      toast.show('已添加同季多版本订阅')
    } else {
      await apiPut('/subscribe', payload)
      toast.show('已保存订阅设置')
    }
    editOpen.value = false
    await loadSubscriptions()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

async function confirmDelete() {
  if (!selectedSub.value) return
  try {
    await apiDelete(`/subscribe/${selectedSub.value.id}`)
    toast.show(`已删除订阅「${selectedSub.value.name}」`)
    deleteConfirmOpen.value = false
    await loadSubscriptions()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除失败')
  }
}

function goDetail(sub: SubscriptionItem) {
  const key = sub.tmdbid ? `tmdb:${sub.tmdbid}` : sub.doubanid ? `douban:${sub.doubanid}` : ''
  if (key) {
    router.push({ path: `/media/${encodeURIComponent(key)}`, query: { type: sub.type } })
  }
}

onMounted(loadSubscriptions)
</script>

<template>
  <AppShell title="订阅" :badge="subs.length">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button
          v-for="t in ['全部', '电视剧', '动画', '电影']"
          :key="t"
          type="button"
          :class="{ on: typeFilter === t }"
          @click="typeFilter = t"
        >
          {{ t }}
        </button>
      </div>
      <input v-model="keyword" type="search" placeholder="筛选片名、清晰度或版本…" class="filter-input" />
      <div class="end row">
        <router-link to="/subscriptions/share" class="btn">
          <AppIcon name="share" />
          订阅分享
        </router-link>
        <router-link to="/discover" class="primary">
          <AppIcon name="plus" />
          发现新剧
        </router-link>
      </div>
    </div>

    <div v-if="loading" class="panel empty">正在加载订阅列表…</div>
    <div v-else-if="subs.length === 0" class="panel empty">
      还没有添加任何订阅。可以去发现页或搜索页订阅喜欢的影片。
      <div>
        <router-link to="/discover" class="primary">去发现页看看</router-link>
      </div>
    </div>

    <div v-else class="split-grid">
      <!-- 左侧分组列表 -->
      <section class="panel list-pane">
        <div v-for="[grp, items] in groupedSubs" :key="grp" class="sub-group">
          <div class="group-head">
            <span>{{ grp }}</span>
            <span class="tag" :class="{ bad: grp === '需要处理' }">{{ items.length }}</span>
          </div>
          <button
            v-for="s in items"
            :key="s.id"
            type="button"
            class="line sub-row"
            :class="{ selected: selectedId === s.id }"
            @click="selectedId = s.id"
          >
            <PosterImg :src="s.poster" :alt="s.name" />
            <span class="grow">
              <b class="clip">
                {{ s.name }}
                <span v-if="s.version_name" class="tag gold">{{ s.version_name }}</span>
              </b>
              <small>
                {{ s.type === '电影' ? '电影' : `S${String(s.season || 1).padStart(2, '0')}` }}
                <template v-if="s.resolution"> · {{ s.resolution }}</template>
                <template v-if="(s.lack_episode || 0) > 0">
                  · <span class="bad">缺 {{ s.lack_episode }} 集</span>
                </template>
              </small>
            </span>
          </button>
        </div>
      </section>

      <!-- 右侧详情 -->
      <section v-if="selectedSub" class="panel detail-pane">
        <div class="between wrap detail-head">
          <div class="row">
            <PosterImg :src="selectedSub.poster" :alt="selectedSub.name" class="detail-poster" />
            <div>
              <h2>
                {{ selectedSub.name }}
                <span v-if="selectedSub.year" class="sub">({{ selectedSub.year }})</span>
              </h2>
              <div class="row wrap" style="margin-top: 6px; gap: 6px">
                <span class="tag">{{ selectedSub.type }}</span>
                <span v-if="selectedSub.type !== '电影'" class="tag">第 {{ selectedSub.season || 1 }} 季</span>
                <span v-if="selectedSub.version_name" class="tag gold">{{ selectedSub.version_name }}</span>
                <span v-if="selectedSub.resolution" class="tag">{{ selectedSub.resolution }}</span>
                <span v-if="selectedSub.best_version" class="tag gold">洗版中</span>
                <span
                  class="tag"
                  :class="
                    selectedSub.state === 'S'
                      ? 'sub'
                      : (selectedSub.lack_episode || 0) > 0 && selectedSub.state === 'R'
                        ? 'bad'
                        : 'ok'
                  "
                >
                  {{ groupKey(selectedSub) }}
                </span>
              </div>
              <small v-if="nextAirAt" style="margin-top: 6px">下次播出：{{ nextAirAt }}</small>
            </div>
          </div>

          <div class="row wrap">
            <button type="button" class="primary" @click="triggerSearch(selectedSub)">
              <AppIcon name="search" />
              立即搜索
            </button>
            <button type="button" class="btn" @click="openEdit(selectedSub, false)">编辑规则</button>
            <button type="button" class="btn" @click="openEdit(selectedSub, true)">+ 同季多版本</button>
            <button type="button" class="btn" @click="togglePause(selectedSub)">
              {{ selectedSub.state === 'S' ? '恢复' : '暂停' }}
            </button>
            <button type="button" class="btn" @click="resetSub(selectedSub)">重置</button>
            <button type="button" class="btn" @click="goDetail(selectedSub)">影片详情</button>
            <button type="button" class="btn danger" @click="deleteConfirmOpen = true">删除</button>
          </div>
        </div>

        <hr class="sep" />

        <!-- 分集区间格子（长番按 30 集分段，不挤压） -->
        <div v-if="selectedSub.type !== '电影'" class="ep-section">
          <div class="between" style="margin-bottom: 10px">
            <h3>分集状态</h3>
            <small>共 {{ episodes.length || selectedSub.total_episode || 0 }} 集 · 缺 {{ selectedSub.lack_episode || 0 }} 集</small>
          </div>
          <div v-if="loadingEpisodes" class="empty">正在读取分集状态…</div>
          <EpisodeGrid
            v-else-if="episodes.length > 0"
            :episodes="episodes"
            :chunk-size="30"
            :selected-episode="selectedEp?.episode ?? null"
            @select="selectedEp = $event"
          />
          <div v-else class="empty">暂无分集明细，可点击「立即搜索」或前往影片详情查看。</div>

          <div v-if="selectedEp" class="ep-detail-box">
            <b>第 {{ selectedEp.episode }} 集 {{ selectedEp.title || '' }}</b>
            <small v-if="selectedEp.air_date">播出日期：{{ selectedEp.air_date }}</small>
            <small v-if="selectedEp.file_path" class="mono">文件：{{ selectedEp.file_path }}</small>
            <div v-if="selectedEp.status === 'lack'" style="margin-top: 8px">
              <button
                type="button"
                class="mutebtn"
                @click="router.push({ path: '/search', query: { q: `${selectedSub.name} S${String(selectedSub.season || 1).padStart(2, '0')}E${String(selectedEp.episode).padStart(2, '0')}` } })"
              >
                单独搜索此集
              </button>
            </div>
          </div>
        </div>

        <hr class="sep" />

        <dl>
          <dt>清晰度 / 质量</dt>
          <dd>{{ [selectedSub.resolution, selectedSub.quality, selectedSub.effect].filter(Boolean).join(' · ') || '沿用全局默认规则' }}</dd>
          <dt>包含关键词</dt>
          <dd>{{ selectedSub.include || '无限制' }}</dd>
          <dt>排除关键词</dt>
          <dd>{{ selectedSub.exclude || '无' }}</dd>
          <dt>下载器与目录</dt>
          <dd>{{ [selectedSub.downloader || '默认下载器', selectedSub.save_path || '自动分类目录'].join(' · ') }}</dd>
        </dl>
      </section>
    </div>

    <!-- 编辑/新增同季版本弹窗 -->
    <AppDialog
      :open="editOpen"
      :title="isNewVersion ? '新增同季多版本订阅' : '编辑订阅规则'"
      @close="editOpen = false"
    >
      <form class="col" @submit.prevent="saveEdit">
        <div class="field">
          <label for="sub-ver">版本名称（同季多版本区分标识）</label>
          <input id="sub-ver" v-model="editForm.version_name" placeholder="例如：1080p 追更 / 4K 收藏版" />
        </div>
        <div class="row">
          <div class="field grow">
            <label for="sub-res">清晰度</label>
            <select id="sub-res" v-model="editForm.resolution">
              <option value="">不限</option>
              <option value="2160p">2160p (4K)</option>
              <option value="1080p">1080p</option>
              <option value="720p">720p</option>
            </select>
          </div>
          <div class="field grow">
            <label for="sub-qual">质量来源</label>
            <select id="sub-qual" v-model="editForm.quality">
              <option value="">不限</option>
              <option value="Blu-ray">Blu-ray / REMUX</option>
              <option value="WEB-DL">WEB-DL</option>
              <option value="HDTV">HDTV</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="sub-inc">包含词（正则）</label>
          <input id="sub-inc" v-model="editForm.include" placeholder="例如：中字|简繁" />
        </div>
        <div class="field">
          <label for="sub-exc">排除词（正则）</label>
          <input id="sub-exc" v-model="editForm.exclude" placeholder="例如：国配|CAM" />
        </div>
        <div class="field">
          <label for="sub-path">保存路径（留空走分类目录）</label>
          <input id="sub-path" v-model="editForm.save_path" placeholder="/media/tv/..." />
        </div>
        <label class="check">
          <input v-model="editForm.best_version" type="checkbox" />
          开启洗版（发现更优规格时自动替换）
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="editOpen = false">取消</button>
          <button type="submit" class="primary">{{ isNewVersion ? '创建版本' : '保存修改' }}</button>
        </div>
      </form>
    </AppDialog>

    <!-- 删除确认弹窗（危险操作按钮为红色） -->
    <AppDialog :open="deleteConfirmOpen" title="删除订阅" @close="deleteConfirmOpen = false">
      <p style="margin-bottom: 16px; color: var(--sub)">
        确定要删除订阅 <b style="color: var(--text)">{{ selectedSub?.name }}</b> 吗？已入库的本地文件不会被删除。
      </p>
      <div class="between">
        <button type="button" class="btn" @click="deleteConfirmOpen = false">取消</button>
        <button type="button" class="btn danger" @click="confirmDelete">确认删除</button>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.filter-input { width: min(260px, 100%); }
.list-pane { padding: 12px 16px; max-height: calc(100dvh - 170px); overflow: auto; }
.sub-group + .sub-group { margin-top: 14px; }
.group-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 12px;
  font-weight: 600;
  color: var(--sub);
  padding: 6px 4px;
}
.sub-row.selected {
  background: var(--pressed);
  border-radius: 10px;
  padding-inline: 8px;
  margin-inline: -8px;
  width: calc(100% + 16px);
}
.detail-pane { padding: 22px; }
.detail-poster { width: 64px; border-radius: 8px; }
.sep { border: 0; border-top: 1px solid var(--line); margin: 18px 0; }
.ep-detail-box {
  margin-top: 12px;
  padding: 12px 14px;
  border-radius: 12px;
  background: var(--raised);
}
</style>
