export const RENAME_TOKEN_MAP: ReadonlyArray<{ cn: string; jinja: string; desc: string }> = [
  { cn: '{片名}', jinja: '{{title}}', desc: '中文或主片名' },
  { cn: '{年份}', jinja: '{{year}}', desc: '上映或首播年份' },
  { cn: '{季}', jinja: '{{season}}', desc: '季号（如 S01）' },
  { cn: '{季集}', jinja: '{{season_episode}}', desc: '季集编号（如 S01E01）' },
  { cn: '{集标题}', jinja: '{{episode_title}}', desc: '单集名称' },
  { cn: '{清晰度}', jinja: '{{videoFormat}}', desc: '如 2160p / 1080p' },
  { cn: '{来源}', jinja: '{{resourceType}}', desc: '如 Blu-ray / WEB-DL' },
  { cn: '{编码}', jinja: '{{videoCodec}}', desc: '如 H265 / H264' },
  { cn: '{制作组}', jinja: '{{releaseGroup}}', desc: '发布小组' },
  { cn: '{扩展名}', jinja: '{{fileExt}}', desc: '文件后缀（含点）' },
]

export function chineseTemplateToJinja(tpl: string): string {
  let out = tpl
  for (const item of RENAME_TOKEN_MAP) {
    out = out.split(item.cn).join(item.jinja)
  }
  return out
}

export function jinjaTemplateToChinese(tpl: string): string {
  let out = tpl
  for (const item of RENAME_TOKEN_MAP) {
    out = out.split(item.jinja).join(item.cn)
  }
  return out
}

export interface RuleDiffRow {
  key: string
  label: string
  mine: string
  theirs: string
  different: boolean
}

export const SHARE_DIFF_FIELDS: ReadonlyArray<{ key: string; label: string }> = [
  { key: 'resolution', label: '清晰度' },
  { key: 'quality', label: '质量来源' },
  { key: 'effect', label: '特效 / HDR' },
  { key: 'include', label: '包含词' },
  { key: 'exclude', label: '排除词' },
  { key: 'filter_groups', label: '过滤规则组' },
  { key: 'sites', label: '限定站点' },
  { key: 'best_version', label: '洗版开关' },
  { key: 'search_imdbid', label: '按 IMDB 搜索' },
  { key: 'save_path', label: '保存目录' },
  { key: 'downloader', label: '下载器' },
  { key: 'episode_group', label: '剧集组' },
  { key: 'start_episode', label: '起始集数' },
  { key: 'total_episode', label: '总集数' },
  { key: 'media_category', label: '媒体分类' },
  { key: 'version_name', label: '订阅版本' },
]

function formatRuleValue(v: unknown): string {
  if (v === undefined || v === null || v === '') return '不限'
  if (Array.isArray(v)) return v.length > 0 ? v.join(', ') : '不限'
  if (typeof v === 'boolean') return v ? '开启' : '关闭'
  if (v === 1) return '开启'
  if (v === 0) return '关闭'
  return String(v)
}

export function computeRuleDiff(
  mine: Record<string, unknown> | null | undefined,
  theirs: Record<string, unknown> | null | undefined,
): RuleDiffRow[] {
  return SHARE_DIFF_FIELDS.map(({ key, label }) => {
    const a = formatRuleValue(mine?.[key])
    const b = formatRuleValue(theirs?.[key])
    return {
      key,
      label,
      mine: a,
      theirs: b,
      different: a !== b,
    }
  })
}
