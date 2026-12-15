<script setup lang="ts">
import { computed, ref, watch } from 'vue'

export interface EpisodeCell {
  episode: number
  status: 'have' | 'loading' | 'lack' | 'later'
  title?: string
  air_date?: string
  file_path?: string
  size_bytes?: number
  resolution?: string
}

const props = withDefaults(
  defineProps<{
    episodes: EpisodeCell[]
    chunkSize?: number
    selectedEpisode?: number | null
  }>(),
  {
    chunkSize: 30,
    selectedEpisode: null,
  },
)

const emit = defineEmits<{
  (e: 'select', ep: EpisodeCell): void
}>()

const activeChunk = ref(0)

const chunks = computed(() => {
  const list = props.episodes || []
  const size = Math.max(1, props.chunkSize)
  const out: { label: string; start: number; end: number; items: EpisodeCell[]; lackCount: number }[] = []
  for (let i = 0; i < list.length; i += size) {
    const slice = list.slice(i, i + size)
    const start = slice[0]?.episode ?? i + 1
    const end = slice[slice.length - 1]?.episode ?? i + slice.length
    const lackCount = slice.filter((x) => x.status === 'lack').length
    out.push({
      label: `${start}–${end}`,
      start,
      end,
      items: slice,
      lackCount,
    })
  }
  return out
})

watch(
  () => props.episodes.length,
  () => {
    // 默认跳到包含最近已播或缺失的区间（通常是最后一段）
    if (chunks.value.length > 0 && activeChunk.value >= chunks.value.length) {
      activeChunk.value = chunks.value.length - 1
    }
  },
  { immediate: true },
)

const visibleItems = computed(() => chunks.value[activeChunk.value]?.items || [])

function statusLabel(s: EpisodeCell['status']): string {
  switch (s) {
    case 'have':
      return '已入库'
    case 'loading':
      return '下载中'
    case 'lack':
      return '缺集'
    default:
      return '未播出'
  }
}
</script>

<template>
  <div class="ep-grid-wrap">
    <div v-if="chunks.length > 1" class="ep-chunks" role="tablist" aria-label="分集区间">
      <button
        v-for="(c, idx) in chunks"
        :key="c.label"
        type="button"
        role="tab"
        :aria-selected="activeChunk === idx"
        :class="{ on: activeChunk === idx }"
        @click="activeChunk = idx"
      >
        {{ c.label }}
        <span v-if="c.lackCount > 0" class="bad-dot">{{ c.lackCount }}</span>
      </button>
    </div>

    <div class="ep-cells">
      <button
        v-for="ep in visibleItems"
        :key="ep.episode"
        type="button"
        class="ep-cell"
        :class="[ep.status, { selected: selectedEpisode === ep.episode }]"
        :title="`第 ${ep.episode} 集 · ${statusLabel(ep.status)}${ep.air_date ? ' · ' + ep.air_date : ''}`"
        @click="emit('select', ep)"
      >
        {{ ep.episode }}
      </button>
    </div>

    <div class="ep-legend">
      <span><i class="dot have"></i>已入库</span>
      <span><i class="dot loading"></i>下载中</span>
      <span><i class="dot lack"></i>缺集</span>
      <span><i class="dot later"></i>未播出</span>
    </div>
  </div>
</template>

<style scoped>
.ep-grid-wrap {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.ep-chunks {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
}
.ep-chunks button {
  padding: 4px 10px;
  border-radius: 8px;
  background: var(--raised);
  color: var(--sub);
  font-size: 12px;
  font-weight: 600;
  min-height: 28px;
}
.ep-chunks button.on {
  background: var(--pressed);
  color: var(--accent);
}
.bad-dot {
  background: var(--alert);
  color: var(--bad);
  border-radius: 99px;
  padding: 0 5px;
  font-size: 11px;
}
.ep-cells {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(42px, 1fr));
  gap: 6px;
}
.ep-cell {
  height: 36px;
  border-radius: 8px;
  font-size: 13px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  background: var(--raised);
  color: var(--sub);
}
.ep-cell.have {
  background: color-mix(in srgb, var(--ok) 16%, var(--raised));
  color: var(--ok);
}
.ep-cell.loading {
  background: color-mix(in srgb, var(--sky) 16%, var(--raised));
  color: var(--sky);
}
.ep-cell.lack {
  background: var(--alert);
  color: var(--bad);
}
.ep-cell.later {
  opacity: 0.55;
}
.ep-cell.selected {
  outline: 2px solid var(--brand);
}
.ep-legend {
  display: flex;
  gap: 14px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--sub);
}
.ep-legend span {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  display: inline-block;
}
.dot.have { background: var(--ok); }
.dot.loading { background: var(--sky); }
.dot.lack { background: var(--bad); }
.dot.later { background: var(--sub); opacity: 0.55; }
</style>
