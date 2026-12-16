<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import PosterImg from '@/components/PosterImg.vue'
import EpisodeGrid, { type EpisodeCell } from '@/components/EpisodeGrid.vue'
import { apiGet, apiPost, formatBytes } from '@/api/client'
import { useToastStore } from '@/stores/toast'

interface MediaInfo {
  title: string
  en_title?: string
  year?: string
  type?: string
  tmdb_id?: number
  douban_id?: string
  bangumi_id?: number
  overview?: string
  poster_path?: string
  backdrop_path?: string
  vote_average?: number
  genres?: Array<{ name?: string } | string>
  number_of_seasons?: number
  number_of_episodes?: number
  release_date?: string
  first_air_date?: string
}

interface SeasonSummary {
  season_number: number
  name?: string
  episode_count?: number
  air_date?: string
}

interface CastMember {
  id?: number
  name: string
  character?: string
  profile_path?: string
}

interface LibraryFile {
  season: number
  episode: number
  path: string
  filename: string
  size_bytes: number
  resolution?: string
}

const route = useRoute()
const router = useRouter()
const toast = useToastStore()

const loading = ref(true)
const media = ref<MediaInfo | null>(null)
const seasons = ref<SeasonSummary[]>([])
const activeSeason = ref(1)
const episodes = ref<EpisodeCell[]>([])
const cast = ref<CastMember[]>([])
const localFiles = ref<LibraryFile[]>([])
const seasonOwnedMap = ref<Record<string, number[]>>({})

// 洗版试算弹窗
const trialOpen = ref(false)
const trialTitle = ref('')
const trialResult = ref<{ matched: boolean; reason?: string; score?: number } | null>(null)

// 重新识别弹窗
const rematchOpen = ref(false)
const rematchTmdb = ref('')
const rematchRename = ref(true)

// 新增订阅/多版本弹窗
const subOpen = ref(false)
const subVersionName = ref('')
const subResolution = ref('1080p')
const subBestVersion = ref(false)

const mediaKey = computed(() => String(route.params.mediaid || ''))
const isMovie = computed(() => (media.value?.type || route.query.type) === '电影')

async function loadMedia() {
  loading.value = true
  try {
    const typeHint = typeof route.query.type === 'string' ? route.query.type : undefined
    const detail = await apiGet<MediaInfo>(`/media/${encodeURIComponent(mediaKey.value)}`, {
      type_name: typeHint,
    })
    media.value = detail

    // 加载本地入库文件明细与媒体服务器已入库分集
    try {
      const lib = await apiGet<{ files?: LibraryFile[]; season_owned?: Record<string, number[]> }>(
        `/library/items/${encodeURIComponent(mediaKey.value)}`,
      )
      localFiles.value = lib?.files || []
      seasonOwnedMap.value = lib?.season_owned || {}
    } catch {
      localFiles.value = []
      seasonOwnedMap.value = {}
    }

    if (detail?.tmdb_id) {
      if (!isMovie.value) {
        try {
          const sList = await apiGet<SeasonSummary[]>('/media/seasons', {
            mediaid: `tmdb:${detail.tmdb_id}`,
            title: detail.title,
            year: detail.year,
          })
          seasons.value = Array.isArray(sList) ? sList.filter((s) => s.season_number > 0) : []
          if (seasons.value.length > 0) {
            activeSeason.value = seasons.value[seasons.value.length - 1].season_number
            await loadSeasonEpisodes(detail.tmdb_id, activeSeason.value)
          }
        } catch {
          seasons.value = []
        }
      }
      try {
        const credits = await apiGet<CastMember[] | { cast?: CastMember[] }>(
          `/tmdb/credits/${detail.tmdb_id}/${encodeURIComponent(isMovie.value ? '电影' : '电视剧')}`,
        )
        cast.value = Array.isArray(credits) ? credits.slice(0, 12) : (credits?.cast || []).slice(0, 12)
      } catch {
        cast.value = []
      }
    }
  } catch {
    media.value = null
  } finally {
    loading.value = false
  }
}

async function loadSeasonEpisodes(tmdbId: number, seasonNum: number) {
  try {
    const eps = await apiGet<Array<{ episode_number: number; name?: string; air_date?: string }>>(
      `/tmdb/${tmdbId}/${seasonNum}`,
    )
    const todayStr = new Date().toISOString().slice(0, 10)
    const ownedSet = new Set<number>([
      ...localFiles.value.filter((f) => f.season === seasonNum).map((f) => f.episode),
      ...(seasonOwnedMap.value[String(seasonNum)] || []),
    ])
    episodes.value = (Array.isArray(eps) ? eps : []).map((e) => {
      let status: EpisodeCell['status'] = 'lack'
      if (ownedSet.has(e.episode_number)) status = 'have'
      else if (e.air_date && e.air_date > todayStr) status = 'later'
      return {
        episode: e.episode_number,
        title: e.name,
        air_date: e.air_date,
        status,
      }
    })
  } catch {
    episodes.value = []
  }
}

async function submitSubscribe() {
  if (!media.value) return
  try {
    await apiPost('/subscribe', {
      name: media.value.title,
      year: media.value.year || '',
      type: isMovie.value ? '电影' : '电视剧',
      tmdbid: media.value.tmdb_id,
      season: isMovie.value ? 0 : activeSeason.value,
      version_name: subVersionName.value.trim(),
      resolution: subResolution.value,
      best_version: subBestVersion.value ? 1 : 0,
    })
    toast.show('已添加订阅')
    subOpen.value = false
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '订阅失败')
  }
}

async function runUpgradeTrial() {
  if (!trialTitle.value.trim()) return
  try {
    const res = await apiPost<{ results?: Array<{ matched: boolean; reason?: string; score?: number }> }>(
      '/system/ruletest/batch',
      {
        candidates: [{ title: trialTitle.value.trim(), seeders: 20, size_bytes: 4 * 1024 ** 3 }],
      },
    )
    trialResult.value = res?.results?.[0] || { matched: false, reason: '未匹配当前过滤规则' }
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '试算失败')
  }
}

async function submitRematch(undo = false) {
  try {
    const res = await apiPost<{ success?: boolean; message?: string; data?: { new_media_key?: string; media_key?: string } }>(
      '/media/rematch',
      {
        media_key: mediaKey.value,
        new_tmdbid: undo ? 0 : Number(rematchTmdb.value),
        new_type: isMovie.value ? '电影' : '电视剧',
        undo,
        rename_files: rematchRename.value,
      },
      { rawEnvelope: true },
    )
    if (res && res.success === false) {
      toast.show(res.message || '操作失败')
      return
    }
    toast.show(res?.message || (undo ? '已撤销重新识别' : '已完成重新识别'))
    rematchOpen.value = false
    const nextKey = undo ? res?.data?.media_key : res?.data?.new_media_key
    if (nextKey && nextKey !== mediaKey.value) {
      await router.replace({ path: `/media/${encodeURIComponent(nextKey)}`, query: route.query })
    } else {
      await loadMedia()
    }
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '操作失败')
  }
}

watch(mediaKey, loadMedia)
onMounted(loadMedia)
</script>

<template>
  <AppShell :title="media?.title || '影片详情'">
    <div v-if="loading" class="panel empty">正在加载影片详情…</div>
    <div v-else-if="!media" class="panel empty">
      未找到对应的影视元数据。
      <div><button type="button" class="btn" @click="router.back()">返回上一页</button></div>
    </div>

    <div v-else class="col" style="gap: 18px">
      <!-- 头图 Hero（无播放按钮） -->
      <section class="panel hero-box">
        <PosterImg
          v-if="media.backdrop_path"
          :src="media.backdrop_path"
          :alt="media.title"
          kind="backdrop"
          class="hero-bg"
        />
        <div class="hero-inner row wrap">
          <PosterImg :src="media.poster_path" :alt="media.title" class="hero-poster" />
          <div class="grow">
            <h2>
              {{ media.title }}
              <span v-if="media.year" class="sub">({{ media.year }})</span>
            </h2>
            <small v-if="media.en_title" style="margin-top: 2px">{{ media.en_title }}</small>
            <div class="row wrap" style="margin: 10px 0; gap: 6px">
              <span class="tag">{{ media.type || '影视' }}</span>
              <span v-if="media.vote_average" class="tag gold">评分 {{ Number(media.vote_average).toFixed(1) }}</span>
              <span v-if="media.tmdb_id" class="tag">TMDB {{ media.tmdb_id }}</span>
              <span v-if="media.release_date || media.first_air_date" class="tag">
                {{ media.release_date || media.first_air_date }}
              </span>
            </div>
            <p class="overview">{{ media.overview || '暂无简介。' }}</p>

            <div class="row wrap" style="margin-top: 14px; gap: 8px">
              <button type="button" class="primary" @click="subOpen = true">
                <AppIcon name="bookmark" />
                订阅 / 添加版本
              </button>
              <button
                type="button"
                class="btn"
                @click="router.push({ path: '/search', query: { q: media.title } })"
              >
                <AppIcon name="search" />
                搜索资源
              </button>
              <button type="button" class="btn" @click="trialTitle = `${media.title}.2160p.WEB-DL.H265`; trialResult = null; trialOpen = true">
                洗版试算
              </button>
              <button type="button" class="btn" @click="rematchTmdb = String(media.tmdb_id || ''); rematchOpen = true">
                重新识别
              </button>
            </div>
          </div>
        </div>
      </section>

      <!-- 分季与分集状态 -->
      <section v-if="!isMovie && seasons.length > 0" class="panel pad-box">
        <div class="between wrap" style="margin-bottom: 12px">
          <h3>分集状态</h3>
          <div class="pill-tabs">
            <button
              v-for="s in seasons"
              :key="s.season_number"
              type="button"
              :class="{ on: activeSeason === s.season_number }"
              @click="activeSeason = s.season_number; media.tmdb_id && loadSeasonEpisodes(media.tmdb_id, s.season_number)"
            >
              第 {{ s.season_number }} 季
            </button>
          </div>
        </div>
        <EpisodeGrid :episodes="episodes" :chunk-size="30" />
      </section>

      <!-- 本地文件位置 -->
      <section class="panel pad-box">
        <h3 style="margin-bottom: 10px">本地文件位置 ({{ localFiles.length }})</h3>
        <div v-if="localFiles.length === 0" class="empty">当前媒体库中尚未关联此作品的本地文件。</div>
        <div v-for="(f, idx) in localFiles" :key="idx" class="line">
          <div class="grow">
            <b class="clip">{{ f.filename }}</b>
            <small class="clip mono">{{ f.path }}</small>
          </div>
          <span v-if="f.resolution" class="tag">{{ f.resolution }}</span>
          <span class="sub">{{ formatBytes(f.size_bytes) }}</span>
        </div>
      </section>

      <!-- 演职员 -->
      <section v-if="cast.length > 0" class="panel pad-box">
        <h3 style="margin-bottom: 12px">演职员</h3>
        <div class="cast-grid">
          <div v-for="(c, idx) in cast" :key="c.id || idx" class="cast-card">
            <PosterImg :src="c.profile_path" :alt="c.name" class="cast-img" />
            <b class="clip">{{ c.name }}</b>
            <small class="clip">{{ c.character || '' }}</small>
          </div>
        </div>
      </section>
    </div>

    <!-- 订阅/多版本弹窗 -->
    <AppDialog :open="subOpen" title="订阅或添加同季版本" @close="subOpen = false">
      <form class="col" @submit.prevent="submitSubscribe">
        <div class="field">
          <label for="md-ver">版本名称（可选）</label>
          <input id="md-ver" v-model="subVersionName" placeholder="例如：1080p 追更 / 4K 收藏版" />
        </div>
        <div class="field">
          <label for="md-res">目标清晰度</label>
          <select id="md-res" v-model="subResolution">
            <option value="">不限</option>
            <option value="2160p">2160p (4K)</option>
            <option value="1080p">1080p</option>
            <option value="720p">720p</option>
          </select>
        </div>
        <label class="check">
          <input v-model="subBestVersion" type="checkbox" />
          开启自动洗版（匹配更优规格后替换）
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="subOpen = false">取消</button>
          <button type="submit" class="primary">确认订阅</button>
        </div>
      </form>
    </AppDialog>

    <!-- 洗版试算弹窗 -->
    <AppDialog :open="trialOpen" title="洗版规则试算" @close="trialOpen = false">
      <div class="col">
        <div class="field">
          <label for="trial-name">输入候选种子标题</label>
          <input id="trial-name" v-model="trialTitle" placeholder="Movie.Name.2160p.WEB-DL.H265.DDP5.1" />
        </div>
        <div v-if="trialResult" class="trial-box">
          <b :class="trialResult.matched ? 'ok' : 'bad'">
            {{ trialResult.matched ? '符合过滤与洗版规则' : '不符合规则' }}
          </b>
          <small v-if="trialResult.reason">{{ trialResult.reason }}</small>
          <small v-if="trialResult.score !== undefined">优先级得分：{{ trialResult.score }}</small>
        </div>
        <div class="between">
          <button type="button" class="btn" @click="trialOpen = false">关闭</button>
          <button type="button" class="primary" @click="runUpgradeTrial">开始试算</button>
        </div>
      </div>
    </AppDialog>

    <!-- 重新识别弹窗 -->
    <AppDialog :open="rematchOpen" title="整部作品重新识别" @close="rematchOpen = false">
      <div class="col">
        <div class="field">
          <label for="rm-tmdb">目标 TMDB 编号</label>
          <input id="rm-tmdb" v-model="rematchTmdb" placeholder="例如：693134" />
        </div>
        <label class="check">
          <input v-model="rematchRename" type="checkbox" />
          同步按新片名重命名媒体库文件
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn danger" @click="submitRematch(true)">撤销改认</button>
          <div class="row">
            <button type="button" class="btn" @click="rematchOpen = false">取消</button>
            <button type="button" class="primary" @click="submitRematch(false)">确认重新识别</button>
          </div>
        </div>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.hero-box {
  position: relative;
  overflow: hidden;
  isolation: isolate;
}
.hero-bg {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  opacity: 0.22;
  z-index: -1;
}
.hero-inner { padding: 24px; align-items: flex-start; gap: 22px; }
.hero-poster { width: 132px; border-radius: 10px; }
.overview { color: var(--sub); max-width: 78ch; line-height: 1.65; }
.pad-box { padding: 18px 22px; }
.cast-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(105px, 1fr));
  gap: 12px;
}
.cast-card { display: flex; flex-direction: column; gap: 4px; }
.cast-img { width: 100%; border-radius: 8px; }
.trial-box { background: var(--raised); padding: 12px 14px; border-radius: 10px; }
</style>
