<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiGet, apiPost } from '@/api/client'
import { useToastStore } from '@/stores/toast'
import {
  RENAME_TOKEN_MAP,
  chineseTemplateToJinja,
  jinjaTemplateToChinese,
} from '@/utils/rules'

interface FilterRuleGroup {
  name: string
  rule_string: string
  media_type?: string
  category?: string
  min_seeders?: number
  min_size_gb?: number
  max_size_gb?: number
  resolutions?: string[]
  include?: string
  exclude?: string
}

interface TrialOutcome {
  title: string
  matched: boolean
  reason?: string
  score: number
  resolution?: string
  source?: string
  codec?: string
}

const toast = useToastStore()
const activeTab = ref<'groups' | 'priority' | 'identifiers' | 'rename'>('groups')

const ruleGroups = ref<FilterRuleGroup[]>([])
const activeGroupIdx = ref(0)
const trialInput = ref(
  'Frieren.S02E10.2160p.WEB-DL.H265.DDP5.1-TeamA\nFrieren.S02E10.1080p.WEB-DL.H264-TeamB\nFrieren.S02E10.720p.HDTV.CAM-Bad',
)
const trialOutcomes = ref<TrialOutcome[]>([])

// 优先级排序
const priorities = ref(['站点优先级', '清晰度', '质量来源', '促销优惠', '制作组偏好'])
const rankOpen = ref(false)

// 识别词试算
const replaceWordsText = ref('')
const excludeWordsText = ref('')
const recTestTitle = ref('[SubGroup] 葬送的芙莉莲 - 10 [1080p][CHS].mkv')
const recEpisodeOffset = ref(0)
const recPreview = ref<{
  steps: Array<{ kind: string; rule: string; before: string; after: string }>
  parsed?: Record<string, unknown>
} | null>(null)

// 重命名格式
const movieFormatCn = ref('{片名} ({年份})/{片名} ({年份}) - {清晰度}{扩展名}')
const tvFormatCn = ref('{片名} ({年份})/{季}/{片名} - {季集} - {集标题}{扩展名}')

const currentGroup = computed(() => ruleGroups.value[activeGroupIdx.value] || null)

async function loadRules() {
  const [groupsRes, idsRes, excRes, envRes] = await Promise.allSettled([
    apiGet<{ value?: FilterRuleGroup[] } | FilterRuleGroup[]>('/system/setting/UserFilterRuleGroups'),
    apiGet<{ value?: string[] } | string[]>('/system/setting/CustomIdentifiers'),
    apiGet<{ value?: string[] } | string[]>('/system/setting/TransferExcludeWords'),
    apiGet<Record<string, string>>('/system/env'),
  ])

  if (groupsRes.status === 'fulfilled') {
    const val = Array.isArray(groupsRes.value) ? groupsRes.value : groupsRes.value?.value
    if (Array.isArray(val) && val.length > 0) {
      ruleGroups.value = val
    } else {
      ruleGroups.value = [
        {
          name: '默认高质量',
          rule_string: '!BLU & 4K > 1080P',
          min_seeders: 2,
          resolutions: ['2160p', '1080p'],
          include: '',
          exclude: 'CAM|TS',
        },
      ]
    }
  }
  if (idsRes.status === 'fulfilled') {
    const val = Array.isArray(idsRes.value) ? idsRes.value : idsRes.value?.value
    if (Array.isArray(val)) replaceWordsText.value = val.join('\n')
  }
  if (excRes.status === 'fulfilled') {
    const val = Array.isArray(excRes.value) ? excRes.value : excRes.value?.value
    if (Array.isArray(val)) excludeWordsText.value = val.join('\n')
  }
  if (envRes.status === 'fulfilled' && envRes.value) {
    if (envRes.value.MOVIE_RENAME_FORMAT) {
      movieFormatCn.value = jinjaTemplateToChinese(envRes.value.MOVIE_RENAME_FORMAT)
    }
    if (envRes.value.TV_RENAME_FORMAT) {
      tvFormatCn.value = jinjaTemplateToChinese(envRes.value.TV_RENAME_FORMAT)
    }
  }
}

function addGroup() {
  ruleGroups.value.push({
    name: `规则组 ${ruleGroups.value.length + 1}`,
    rule_string: '1080P',
    min_seeders: 1,
    resolutions: ['1080p'],
    include: '',
    exclude: '',
  })
  activeGroupIdx.value = ruleGroups.value.length - 1
}

async function saveGroups() {
  try {
    await apiPost('/system/setting/UserFilterRuleGroups', ruleGroups.value)
    toast.show('已保存过滤规则组（兼容 V2 格式）')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

async function runBatchTrial() {
  const g = currentGroup.value
  const lines = trialInput.value
    .split('\n')
    .map((s) => s.trim())
    .filter(Boolean)
  if (lines.length === 0) return
  try {
    const res = await apiPost<{ results?: TrialOutcome[] }>('/system/ruletest/batch', {
      group_name: g?.name || '',
      rule_string: g?.rule_string || '',
      include: g?.include || '',
      exclude: g?.exclude || '',
      min_seeders: g?.min_seeders || 0,
      min_size_gb: g?.min_size_gb || 0,
      max_size_gb: g?.max_size_gb || 0,
      resolutions: g?.resolutions || [],
      candidates: lines.map((title) => ({
        title,
        site: '试算样本',
        size_bytes: 3 * 1024 ** 3,
        seeders: 15,
        promo: title.includes('2160p') ? 'Free' : '',
      })),
    })
    trialOutcomes.value = res?.results || []
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '试算失败')
  }
}

function movePriority(idx: number, dir: -1 | 1) {
  const target = idx + dir
  if (target < 0 || target >= priorities.value.length) return
  const arr = [...priorities.value]
  ;[arr[idx], arr[target]] = [arr[target], arr[idx]]
  priorities.value = arr
}

async function runRecognizePreview() {
  try {
    const res = await apiPost<{
      steps: Array<{ kind: string; rule: string; before: string; after: string }>
      parsed?: Record<string, unknown>
    }>('/media/recognize/preview', {
      title: recTestTitle.value,
      replace_words: replaceWordsText.value.split('\n').filter(Boolean),
      exclude_words: excludeWordsText.value.split('\n').filter(Boolean),
      episode_offset: recEpisodeOffset.value,
    })
    recPreview.value = res
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '预览失败')
  }
}

async function saveIdentifiers() {
  try {
    await Promise.all([
      apiPost('/system/setting/CustomIdentifiers', replaceWordsText.value.split('\n').filter(Boolean)),
      apiPost('/system/setting/TransferExcludeWords', excludeWordsText.value.split('\n').filter(Boolean)),
    ])
    toast.show('已保存自定义识别词与屏蔽词')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

function insertToken(target: 'movie' | 'tv', token: string) {
  if (target === 'movie') movieFormatCn.value += token
  else tvFormatCn.value += token
}

async function saveRenameFormats() {
  try {
    await apiPost('/system/env', {
      MOVIE_RENAME_FORMAT: chineseTemplateToJinja(movieFormatCn.value),
      TV_RENAME_FORMAT: chineseTemplateToJinja(tvFormatCn.value),
    })
    toast.show('已保存重命名格式')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存失败')
  }
}

onMounted(loadRules)
</script>

<template>
  <AppShell title="规则设置">
    <div class="tabs" style="margin-bottom: 18px">
      <button type="button" :class="{ active: activeTab === 'groups' }" @click="activeTab = 'groups'">过滤规则组与试算</button>
      <button type="button" :class="{ active: activeTab === 'priority' }" @click="activeTab = 'priority'">优先级排序</button>
      <button type="button" :class="{ active: activeTab === 'identifiers' }" @click="activeTab = 'identifiers'">识别词与屏蔽词</button>
      <button type="button" :class="{ active: activeTab === 'rename' }" @click="activeTab = 'rename'">重命名格式</button>
    </div>

    <!-- 过滤规则组与实时试算 -->
    <div v-if="activeTab === 'groups'" class="split-grid">
      <section class="panel pad-box">
        <div class="between" style="margin-bottom: 12px">
          <h3>规则组</h3>
          <button type="button" class="btn" @click="addGroup">
            <AppIcon name="plus" :size="15" />
            新建
          </button>
        </div>
        <button
          v-for="(g, idx) in ruleGroups"
          :key="idx"
          type="button"
          class="line"
          :class="{ on: activeGroupIdx === idx }"
          @click="activeGroupIdx = idx"
        >
          <span class="grow">
            <b>{{ g.name }}</b>
            <small class="clip">{{ g.rule_string || '结构化规则' }}</small>
          </span>
        </button>
      </section>

      <section v-if="currentGroup" class="panel pad-box col">
        <div class="between">
          <h3>{{ currentGroup.name }}</h3>
          <button type="button" class="primary" @click="saveGroups">保存规则组</button>
        </div>

        <div class="row wrap">
          <div class="field grow">
            <label for="rg-name">规则组名称</label>
            <input id="rg-name" v-model="currentGroup.name" />
          </div>
          <div class="field grow">
            <label for="rg-expr">V2 兼容表达式（保留供经典界面读取）</label>
            <input id="rg-expr" v-model="currentGroup.rule_string" />
          </div>
        </div>

        <details class="advanced">
          <summary>高级条件（包含词、排除词、做种数、体积上下限）</summary>
          <div class="col" style="margin-top: 12px">
            <div class="row wrap">
              <div class="field grow">
                <label for="rg-inc">包含词（正则）</label>
                <input id="rg-inc" v-model="currentGroup.include" placeholder="例如：中字|简繁" />
              </div>
              <div class="field grow">
                <label for="rg-exc">排除词（正则）</label>
                <input id="rg-exc" v-model="currentGroup.exclude" placeholder="例如：CAM|TS|枪版" />
              </div>
            </div>
            <div class="row wrap">
              <div class="field grow">
                <label for="rg-seed">最少做种数</label>
                <input id="rg-seed" v-model.number="currentGroup.min_seeders" type="number" min="0" />
              </div>
              <div class="field grow">
                <label for="rg-min">最小体积 (GB)</label>
                <input id="rg-min" v-model.number="currentGroup.min_size_gb" type="number" step="0.1" min="0" />
              </div>
              <div class="field grow">
                <label for="rg-max">最大体积 (GB)</label>
                <input id="rg-max" v-model.number="currentGroup.max_size_gb" type="number" step="0.1" min="0" />
              </div>
            </div>
          </div>
        </details>

        <hr style="border: 0; border-top: 1px solid var(--line)" />

        <div class="col">
          <div class="between">
            <h3>实时批量试算</h3>
            <button type="button" class="mutebtn" @click="runBatchTrial">运行试算</button>
          </div>
          <textarea v-model="trialInput" rows="3" placeholder="每行一条候选种子标题"></textarea>
          <div v-if="trialOutcomes.length > 0" class="col" style="gap: 6px">
            <div v-for="(o, idx) in trialOutcomes" :key="idx" class="trial-row">
              <span class="tag" :class="o.matched ? 'ok' : 'bad'">{{ o.matched ? `通过 · ${o.score}分` : '淘汰' }}</span>
              <span class="grow clip">{{ o.title }}</span>
              <small v-if="o.reason" class="bad">{{ o.reason }}</small>
              <small v-else class="ok">{{ [o.resolution, o.source, o.codec].filter(Boolean).join(' · ') }}</small>
            </div>
          </div>
        </div>
      </section>
    </div>

    <!-- 优先级排序 -->
    <section v-else-if="activeTab === 'priority'" class="panel pad-box col">
      <div class="between">
        <div>
          <h3>下载决策优先级</h3>
          <small>当多条候选资源同时满足规则组时，按从上到下的维度依次择优</small>
        </div>
        <button type="button" class="btn" @click="rankOpen = true">调整排序</button>
      </div>
      <div v-for="(p, idx) in priorities" :key="p" class="line">
        <span class="tag gold">{{ idx + 1 }}</span>
        <b class="grow">{{ p }}</b>
        <div class="row" style="gap: 4px">
          <button type="button" class="btn" :disabled="idx === 0" @click="movePriority(idx, -1)">上移</button>
          <button type="button" class="btn" :disabled="idx === priorities.length - 1" @click="movePriority(idx, 1)">下移</button>
        </div>
      </div>
    </section>

    <!-- 识别词与分步预览 -->
    <section v-else-if="activeTab === 'identifiers'" class="panel pad-box col">
      <div class="between">
        <h3>自定义识别词（替换词与屏蔽词）</h3>
        <button type="button" class="primary" @click="saveIdentifiers">保存识别词</button>
      </div>
      <div class="row wrap">
        <div class="field grow">
          <label for="id-rep">替换词（每行 原正则 =&gt; 目标文本）</label>
          <textarea id="id-rep" v-model="replaceWordsText" rows="5" placeholder="第(\d+)话 => E$1"></textarea>
        </div>
        <div class="field grow">
          <label for="id-exc">屏蔽词（每行一条正则）</label>
          <textarea id="id-exc" v-model="excludeWordsText" rows="5" placeholder="\[SubGroup\]"></textarea>
        </div>
      </div>

      <div class="row wrap">
        <input v-model="recTestTitle" class="grow" placeholder="输入文件名进行无副作用分步试算" />
        <input v-model.number="recEpisodeOffset" type="number" style="width: 110px" aria-label="集数偏移" />
        <button type="button" class="mutebtn" @click="runRecognizePreview">逐步预览</button>
      </div>

      <div v-if="recPreview" class="preview-box">
        <div v-for="(st, i) in recPreview.steps" :key="i" style="margin-bottom: 6px">
          <span class="tag">{{ st.kind }}</span>
          <small style="display: inline; margin-left: 8px">{{ st.before }} → {{ st.after }}</small>
        </div>
        <div v-if="recPreview.parsed" style="margin-top: 8px">
          <b class="ok">解析结果：</b>
          {{ recPreview.parsed.name }} · {{ recPreview.parsed.type }} · S{{ recPreview.parsed.season }}E{{ recPreview.parsed.episode }} · {{ recPreview.parsed.resolution }}
        </div>
      </div>
    </section>

    <!-- 重命名格式 -->
    <section v-else-if="activeTab === 'rename'" class="panel pad-box col">
      <div class="between">
        <div>
          <h3>重命名格式</h3>
          <small>使用中文变量芯片编辑，保存时自动转换为后端 Jinja2 模板</small>
        </div>
        <button type="button" class="primary" @click="saveRenameFormats">保存格式</button>
      </div>

      <div class="row wrap" style="gap: 6px">
        <button
          v-for="t in RENAME_TOKEN_MAP"
          :key="t.cn"
          type="button"
          class="tag"
          :title="`${t.desc} (${t.jinja})`"
          @click="insertToken('tv', t.cn)"
        >
          {{ t.cn }}
        </button>
      </div>

      <div class="field">
        <label for="fmt-movie">电影重命名格式</label>
        <input id="fmt-movie" v-model="movieFormatCn" />
        <small class="mono">Jinja2：{{ chineseTemplateToJinja(movieFormatCn) }}</small>
      </div>
      <div class="field">
        <label for="fmt-tv">电视剧 / 动画重命名格式</label>
        <input id="fmt-tv" v-model="tvFormatCn" />
        <small class="mono">Jinja2：{{ chineseTemplateToJinja(tvFormatCn) }}</small>
      </div>
    </section>

    <AppDialog :open="rankOpen" title="优先级说明" @close="rankOpen = false">
      <p style="color: var(--sub); margin-bottom: 14px">
        可直接在列表中通过上移/下移调整五个决策维度的权重顺序，规则组试算会即时反映排序结果。
      </p>
      <button type="button" class="primary" @click="rankOpen = false">知道了</button>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.pad-box { padding: 18px 22px; }
details.advanced {
  background: var(--raised);
  padding: 12px 14px;
  border-radius: 12px;
}
details.advanced summary { cursor: pointer; font-weight: 600; color: var(--text); }
.trial-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--raised);
}
.preview-box {
  background: var(--raised);
  padding: 12px 14px;
  border-radius: 10px;
}
</style>
