import { describe, expect, it } from 'vitest'
import { chineseTemplateToJinja, computeRuleDiff, jinjaTemplateToChinese } from '@/utils/rules'

describe('Rename template bidirectional mapping & 16-field rule diff', () => {
  it('round-trips Chinese rename chips and Jinja2 variables', () => {
    const cn = '{片名} ({年份})/{季}/{片名} - {季集} - {清晰度}{扩展名}'
    const jinja = chineseTemplateToJinja(cn)
    expect(jinja).toBe('{{title}} ({{year}})/{{season}}/{{title}} - {{season_episode}} - {{videoFormat}}{{fileExt}}')
    expect(jinjaTemplateToChinese(jinja)).toBe(cn)
  })

  it('computes 16-field subscription rule diff accurately', () => {
    const mine = { resolution: '1080p', quality: 'WEB-DL', best_version: 0, include: '简繁' }
    const theirs = { resolution: '2160p', quality: 'WEB-DL', best_version: 1, include: '简繁' }
    const rows = computeRuleDiff(mine, theirs)
    expect(rows.length).toBe(16)
    const diffKeys = rows.filter((r) => r.different).map((r) => r.key)
    expect(diffKeys).toEqual(['resolution', 'best_version'])
  })
})
