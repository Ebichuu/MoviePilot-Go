<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import PosterImg from '@/components/PosterImg.vue'
import { apiDelete, apiGet, apiPost } from '@/api/client'
import { useToastStore } from '@/stores/toast'
import { computeRuleDiff } from '@/utils/rules'

interface ShareItem {
  id: number
  subscribe_id?: number
  share_title: string
  share_comment?: string
  share_user?: string
  count?: number
  name: string
  year?: string
  type?: string
  tmdbid?: number
  season?: number
  poster?: string
  resolution?: string
  quality?: string
  effect?: string
  include?: string
  exclude?: string
  filter_groups?: string[]
  best_version?: number
  save_path?: string
  [key: string]: unknown
}

interface MySub {
  id: number
  name: string
  year?: string
  season?: number
  tmdbid?: number
  resolution?: string
  quality?: string
  effect?: string
  include?: string
  exclude?: string
  filter_groups?: string[]
  best_version?: number
  save_path?: string
  [key: string]: unknown
}

const toast = useToastStore()

const activeTab = ref<'popular' | 'shares' | 'mine'>('popular')
const loading = ref(true)
const items = ref<ShareItem[]>([])
const mySubs = ref<MySub[]>([])

// 规则对比弹窗（默认仅显示差异）
const compareTarget = ref<ShareItem | null>(null)
const onlyDiff = ref(true)

// 分享我的订阅弹窗
const shareOpen = ref(false)
const shareSubId = ref<number>(0)
const shareTitle = ref('')
const shareComment = ref('')

const matchedLocalSub = computed(() => {
  if (!compareTarget.value) return null
  return (
    mySubs.value.find(
      (s) =>
        (compareTarget.value?.tmdbid && s.tmdbid === compareTarget.value.tmdbid) ||
        s.name === compareTarget.value?.name,
    ) || null
  )
})

const diffRows = computed(() => {
  if (!compareTarget.value) return []
  const all = computeRuleDiff(matchedLocalSub.value, compareTarget.value)
  return onlyDiff.value ? all.filter((r) => r.different) : all
})

async function loadList() {
  loading.value = true
  try {
    const endpoint =
      activeTab.value === 'popular'
        ? '/subscribe/popular'
        : '/subscribe/shares'
    const list = await apiGet<ShareItem[]>(endpoint, {
      mine: activeTab.value === 'mine' ? true : undefined,
    })
    items.value = Array.isArray(list) ? list : []
  } catch {
    items.value = []
  } finally {
    loading.value = false
  }
}

async function loadMySubs() {
  try {
    const list = await apiGet<MySub[]>('/subscribe')
    mySubs.value = Array.isArray(list) ? list : []
    if (mySubs.value[0] && !shareSubId.value) {
      shareSubId.value = mySubs.value[0].id
      shareTitle.value = mySubs.value[0].name
    }
  } catch {
    mySubs.value = []
  }
}

async function forkShare(s: ShareItem) {
  try {
    await apiPost('/subscribe/fork', s)
    toast.show(`已复用订阅：${s.name || s.share_title}`)
    compareTarget.value = null
    await loadMySubs()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '复用订阅失败')
  }
}

async function submitShareMine() {
  if (!shareSubId.value) {
    toast.show('请先选择一个订阅')
    return
  }
  try {
    await apiPost('/subscribe/share', {
      subscribe_id: shareSubId.value,
      share_title: shareTitle.value.trim(),
      share_comment: shareComment.value.trim(),
    })
    toast.show('已发布订阅分享')
    shareOpen.value = false
    activeTab.value = 'mine'
    await loadList()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '分享失败')
  }
}

async function cancelShare(s: ShareItem) {
  try {
    await apiDelete(`/subscribe/share/${s.id}`)
    toast.show('已取消分享')
    await loadList()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '取消分享失败')
  }
}

onMounted(async () => {
  await Promise.all([loadMySubs(), loadList()])
})
</script>

<template>
  <AppShell title="订阅分享">
    <div class="controls-bar">
      <div class="pill-tabs">
        <button type="button" :class="{ on: activeTab === 'popular' }" @click="activeTab = 'popular'; loadList()">热门订阅</button>
        <button type="button" :class="{ on: activeTab === 'shares' }" @click="activeTab = 'shares'; loadList()">社区分享</button>
        <button type="button" :class="{ on: activeTab === 'mine' }" @click="activeTab = 'mine'; loadList()">我的分享</button>
      </div>
      <button type="button" class="primary end" @click="shareOpen = true">
        <AppIcon name="share" />
        分享我的订阅
      </button>
    </div>

    <div v-if="loading" class="panel empty">正在加载订阅分享…</div>
    <div v-else-if="items.length === 0" class="panel empty">当前分类暂无分享记录。</div>

    <div v-else class="share-grid">
      <article v-for="(s, idx) in items" :key="s.id || idx" class="panel share-card">
        <div class="row" style="align-items: flex-start">
          <PosterImg :src="s.poster" :alt="s.name || s.share_title" class="share-poster" />
          <div class="grow">
            <b class="clip">{{ s.share_title || s.name }}</b>
            <small>{{ [s.year, s.type, s.share_user ? `by ${s.share_user}` : ''].filter(Boolean).join(' · ') }}</small>
            <p v-if="s.share_comment" class="comment">{{ s.share_comment }}</p>
            <div class="row wrap" style="margin-top: 8px; gap: 6px">
              <span v-if="s.resolution" class="tag">{{ s.resolution }}</span>
              <span v-if="s.quality" class="tag">{{ s.quality }}</span>
              <span v-if="s.count" class="tag gold">复用 {{ s.count }}</span>
            </div>
          </div>
        </div>
        <div class="between" style="margin-top: 12px">
          <button type="button" class="btn" @click="onlyDiff = true; compareTarget = s">
            规则对比
          </button>
          <button
            v-if="activeTab === 'mine'"
            type="button"
            class="btn danger"
            @click="cancelShare(s)"
          >
            取消分享
          </button>
          <button v-else type="button" class="primary" @click="forkShare(s)">
            复用订阅
          </button>
        </div>
      </article>
    </div>

    <!-- 规则逐项对比弹窗（默认只显示差异） -->
    <AppDialog
      :open="Boolean(compareTarget)"
      :title="matchedLocalSub ? '规则对比（已订阅）' : '复用订阅规则预览'"
      wide
      @close="compareTarget = null"
    >
      <template v-if="compareTarget">
        <div class="between wrap" style="margin-bottom: 12px">
          <b>{{ compareTarget.share_title || compareTarget.name }}</b>
          <label class="check">
            <input v-model="onlyDiff" type="checkbox" />
            只显示差异项
          </label>
        </div>

        <div v-if="diffRows.length === 0" class="empty">所有 16 项规则配置完全一致。</div>
        <div v-else class="diff-table">
          <div class="diff-row diff-head">
            <span>规则项</span>
            <span>我的设置</span>
            <span>对方规则</span>
          </div>
          <div
            v-for="r in diffRows"
            :key="r.key"
            class="diff-row"
            :class="{ changed: r.different }"
          >
            <span class="sub">{{ r.label }}</span>
            <span>{{ r.mine }}</span>
            <b :class="{ gold: r.different }">{{ r.theirs }}</b>
          </div>
        </div>

        <div class="between" style="margin-top: 16px">
          <button type="button" class="btn" @click="compareTarget = null">关闭</button>
          <button type="button" class="primary" @click="forkShare(compareTarget)">
            {{ matchedLocalSub ? '改用对方规则' : '复用此订阅' }}
          </button>
        </div>
      </template>
    </AppDialog>

    <!-- 分享我的订阅弹窗 -->
    <AppDialog :open="shareOpen" title="分享我的订阅" @close="shareOpen = false">
      <form class="col" @submit.prevent="submitShareMine">
        <div class="field">
          <label for="sh-sub">选择本地订阅</label>
          <select id="sh-sub" v-model.number="shareSubId">
            <option v-for="s in mySubs" :key="s.id" :value="s.id">
              {{ s.name }} {{ s.season ? `S${String(s.season).padStart(2, '0')}` : '' }}
            </option>
          </select>
        </div>
        <div class="field">
          <label for="sh-title">分享标题</label>
          <input id="sh-title" v-model="shareTitle" placeholder="例如：葬送的芙莉莲 S02 1080p 简繁追更" />
        </div>
        <div class="field">
          <label for="sh-note">规则说明（可选）</label>
          <textarea id="sh-note" v-model="shareComment" rows="3" placeholder="说明偏好字幕组、画质或过滤条件"></textarea>
        </div>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="shareOpen = false">取消</button>
          <button type="submit" class="primary">发布分享</button>
        </div>
      </form>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.share-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
  gap: 16px;
}
.share-card { padding: 16px 18px; }
.share-poster { width: 54px; border-radius: 8px; }
.comment { margin-top: 6px; font-size: 13px; color: var(--sub); }
.diff-table {
  border: 1px solid var(--line);
  border-radius: 12px;
  overflow: hidden;
}
.diff-row {
  display: grid;
  grid-template-columns: 120px 1fr 1fr;
  gap: 10px;
  padding: 9px 14px;
  border-bottom: 1px solid var(--line);
  font-size: 13px;
}
.diff-row:last-child { border-bottom: 0; }
.diff-head { background: var(--raised); font-weight: 600; }
.diff-row.changed { background: color-mix(in srgb, var(--brand) 7%, transparent); }
</style>
