import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import EpisodeGrid, { type EpisodeCell } from '@/components/EpisodeGrid.vue'

describe('EpisodeGrid long-running show chunking (e.g. Conan 1180 eps)', () => {
  it('splits 1180 episodes into 30-episode ranges without crowding', () => {
    const eps: EpisodeCell[] = Array.from({ length: 1180 }, (_, idx) => {
      const ep = idx + 1
      const missing = [36, 307, 739, 1085, 1164, 1177].includes(ep)
      return {
        episode: ep,
        status: ep === 1180 ? 'later' : ep === 1179 ? 'loading' : missing ? 'lack' : 'have',
      }
    })
    const wrapper = mount(EpisodeGrid, {
      props: { episodes: eps, chunkSize: 30 },
    })
    const tabs = wrapper.findAll('[role="tab"]')
    expect(tabs.length).toBe(Math.ceil(1180 / 30))
    // 每次只渲染当前区间（<= 30 集），不会把 1180 个按钮同时挤在屏幕上
    const cells = wrapper.findAll('.ep-cell')
    expect(cells.length).toBeLessThanOrEqual(30)
    expect(cells.length).toBeGreaterThan(0)
    // 缺集标记可见
    expect(wrapper.findAll('.bad-dot').length).toBeGreaterThan(0)
  })
})
