// AI 健康度报表（POST /api/ops/get_ai_health_metrics）：
// 放进 app/utils/ 且不依赖 Nuxt 自动导入，便于单元测试直接验证口径、边界和排序。
import type { components } from '~/utils/api'
import { briefWriter, type BriefPart } from './report'

type Schema = components['schemas']

export type AIHealthPeriodDays = 7 | 14 | 30
export type AIHealthExecution = Schema['AIHealthExecution']
export type AIHealthSlotFill = Schema['AIHealthSlotfill']
export type AIHealthTool = Schema['AIHealthTool']
export type AIHealthProactive = Schema['AIHealthProactive']
export type AIHealthAlert = Schema['AIHealthAlert']
export type AIHealthOnlineQualityDay = Schema['AIHealthOnlineQualityDay']
export type AIHealthOnlineQuality = Schema['AIHealthOnlineQuality']
// OpenAPI 将延迟分位与预算占比标为 number；前端口径同时兼容 null（无样本/未设上限）与字符串金额。
export type AIHealthLatencyAndCost = Omit<
  Schema['AIHealthLatencyAndCost'],
  'first_reply_p50_ms' | 'first_reply_p90_ms' | 'first_reply_p95_ms' | 'total_p50_ms' | 'total_p95_ms' | 'daily_budget_used_pct' | 'estimated_cost_yuan'
> & {
  first_reply_p50_ms: number | null
  first_reply_p90_ms: number | null
  first_reply_p95_ms: number | null
  total_p50_ms: number | null
  total_p95_ms: number | null
  daily_budget_used_pct: number | null
  estimated_cost_yuan: number | string
}
export type AIHealthMetrics = Omit<Schema['AIHealthMetrics'], 'latency_and_cost'> & {
  latency_and_cost: AIHealthLatencyAndCost
}

export type AIHealthPeriodKey = `${AIHealthPeriodDays}`
export type AIHealthToolSortMode = 'calls' | 'errors'
export type AIHealthAlertSeverity = 'error' | 'warning'

export const AI_HEALTH_PERIODS: { key: AIHealthPeriodKey, days: AIHealthPeriodDays, label: string }[] = [
  { key: '7', days: 7, label: '近 7 天' },
  { key: '14', days: 14, label: '近 14 天' },
  { key: '30', days: 30, label: '近 30 天' }
]

// 规范化后端返回的健康度快照：兜底缺省子对象、null 数组与工具 error_kinds。
export function normalizeAIHealthMetrics(raw: unknown, days: AIHealthPeriodDays): AIHealthMetrics | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Partial<AIHealthMetrics>
  const oq = r.online_quality
  return {
    days: r.days ?? days,
    from: r.from ?? '',
    to: r.to ?? '',
    execution: r.execution ?? {
      chat_turns: 0, drafts_total: 0, drafts_confirmed: 0, drafts_confirmed_modified: 0,
      drafts_rejected: 0, drafts_expired: 0, direct_actions: 0, direct_undone: 0
    },
    slotfill: r.slotfill ?? {
      total: 0, direct: 0, draft: 0, choice: 0, missing: 0, conflict: 0, error: 0, one_shot_rate: 0
    },
    tools: (r.tools ?? []).map(tool => ({ ...tool, error_kinds: tool.error_kinds ?? {} })),
    proactive: r.proactive ?? {
      events_total: 0, runs_succeeded: 0, runs_failed: 0, reminders_sent: 0,
      reminders_acted: 0, backlog_pending: 0, dead_letter_failed: 0
    },
    latency_and_cost: r.latency_and_cost ?? {
      first_reply_p50_ms: null, first_reply_p90_ms: null, first_reply_p95_ms: null,
      total_p50_ms: null, total_p95_ms: null, input_tokens: 0, cache_hit_tokens: 0,
      output_tokens: 0, cache_hit_rate: 0, estimated_cost_yuan: 0, daily_budget_used_pct: null
    },
    online_quality: {
      sampled_turns: oq?.sampled_turns ?? 0,
      judged_turns: oq?.judged_turns ?? 0,
      avg_faithfulness: oq?.avg_faithfulness ?? null,
      avg_relevancy: oq?.avg_relevancy ?? null,
      loop_rate: oq?.loop_rate ?? 0,
      avg_context_utilization_pct: oq?.avg_context_utilization_pct ?? 0,
      daily_trend: Array.isArray(oq?.daily_trend) ? oq.daily_trend : []
    },
    active_alerts: r.active_alerts ?? []
  }
}

// 通用比率：分母为 0 或非法数时返回 null，避免 NaN / Infinity。
export function calcRate(part: number, whole: number): number | null {
  if (!Number.isFinite(part) || !Number.isFinite(whole) || whole <= 0) return null
  return part / whole
}

// 槽位一次命中率：无调用返回 null；优先用后端下发的 one_shot_rate，缺失时按 (direct + draft) / total 回算。
export function slotFillOneShotRate(slotfill: AIHealthSlotFill): number | null {
  if (!Number.isFinite(slotfill.total) || slotfill.total <= 0) return null
  if (Number.isFinite(slotfill.one_shot_rate) && slotfill.one_shot_rate >= 0) return slotfill.one_shot_rate
  return calcRate(slotfill.direct + slotfill.draft, slotfill.total)
}

export const draftConfirmRate = (exec: AIHealthExecution) => calcRate(exec.drafts_confirmed + exec.drafts_confirmed_modified, exec.drafts_total)
export const directUndoRate = (exec: AIHealthExecution) => calcRate(exec.direct_undone, exec.direct_actions)
export const reminderActionRate = (proactive: AIHealthProactive) => calcRate(proactive.reminders_acted, proactive.reminders_sent)
export const proactiveRunSuccessRate = (proactive: AIHealthProactive) => calcRate(proactive.runs_succeeded, proactive.runs_succeeded + proactive.runs_failed)
export const toolSuccessRate = (tool: AIHealthTool) => calcRate(tool.ok_count, tool.calls)
export const toolErrorRate = (tool: AIHealthTool) => calcRate(tool.error_count, tool.calls)

// 缓存命中率：无输入 token 时返回 null。
export function cacheHitRate(lc: AIHealthLatencyAndCost): number | null {
  if (!Number.isFinite(lc.input_tokens) || lc.input_tokens <= 0) return null
  if (Number.isFinite(lc.cache_hit_rate) && lc.cache_hit_rate >= 0) return lc.cache_hit_rate
  return calcRate(lc.cache_hit_tokens, lc.input_tokens)
}

// 比率（0..1）写成百分比；无样本写「—」。
export function formatPercent(rate: number | null | undefined, digits = 0): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return '—'
  const pct = rate * 100
  return `${digits > 0 ? pct.toFixed(digits) : Math.round(pct)}%`
}

// 每日预算占比（后端已按 0..100+ 百分比点给出）；未设上限（null）写「未设上限」。
export function formatBudgetPct(pct: number | null | undefined): string {
  if (pct === null || pct === undefined || !Number.isFinite(pct) || pct < 0) return '未设上限'
  return `${Math.round(pct)}%`
}

// 上下文窗口占用率（0..100 百分比点）：无样本写「—」，极小正数保留一位小数。
export function formatContextUtilPct(pct: number | null | undefined): string {
  if (pct === null || pct === undefined || !Number.isFinite(pct) || pct < 0) return '—'
  if (pct === 0) return '0%'
  if (pct < 1) return `${pct.toFixed(1)}%`
  return `${pct >= 10 ? Math.round(pct) : pct.toFixed(1)}%`
}

// 耗时（毫秒）：不足 1 秒写整数 ms，1 秒及以上写一位小数秒；无样本写「—」。
export function formatLatencyMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)} ms`
  return `${(ms / 1000).toFixed(1)} 秒`
}

// 整数计数。
export function formatCount(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return '—'
  return Math.round(value).toLocaleString('zh-CN')
}

// Token 数量：过万写成「x.x 万」，其余千分位整数。
export function formatTokens(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return '—'
  const n = Math.round(value)
  if (n >= 10_000) return `${(n / 10_000).toFixed(1)} 万`
  return n.toLocaleString('zh-CN')
}

// 估算花费（元）：0 写「¥0」，极小正数写「<¥0.01」，其余保留两位小数。
export function formatCostYuan(value: number | string | null | undefined): string {
  if (value === null || value === undefined || value === '') return '—'
  const n = Number(value)
  if (!Number.isFinite(n)) return '—'
  if (n === 0) return '¥0'
  if (n > 0 && n < 0.01) return '<¥0.01'
  return `¥${n.toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`
}

const ALERT_KIND_LABELS: Record<string, string> = {
  spend_100: '今日 AI 额度已用完',
  spend_80: '今日 AI 花费接近上限',
  failed_events: '后台任务失败偏多',
  retrying_events: '后台任务持续重试',
  draft_rejections: 'AI 草稿被拒偏多',
  answer_latency: 'AI 回答变慢',
  memory_nightly_behind: '夜间记忆整理积压',
  slotfill_low_hit_rate: '任务一次命中率偏低',
  slotfill_one_shot: '任务一次命中率偏低',
  slotfill_hit_rate: '任务一次命中率偏低',
  direct_undo_spike: '直执撤回偏多',
  direct_action_undo: '直执撤回偏多',
  online_faithfulness_drop: '回答忠实度下降',
  online_relevancy_drop: '回答相关性下降',
  online_loop_spike: '工具重复循环偏高'
}

const ERROR_ALERT_KINDS = new Set([
  'spend_100',
  'failed_events',
  'direct_undo_spike',
  'direct_action_undo'
])

// 告警类型中文名；工具类告警形如 tool_errors:<tool_name>，未知种类原样返回。
export function alertKindLabel(kind: string): string {
  if (kind.startsWith('tool_errors:')) {
    const toolName = kind.slice('tool_errors:'.length)
    return toolName ? `工具 ${toolName} 报错偏多` : '工具报错偏多'
  }
  return ALERT_KIND_LABELS[kind] ?? kind
}

// 告警级别：阻断或高报错类标 error（红签），提醒或退化类标 warning（黄签）。
export function alertSeverity(kind: string): AIHealthAlertSeverity {
  if (kind.startsWith('tool_errors:') || ERROR_ALERT_KINDS.has(kind)) return 'error'
  return 'warning'
}

function alertTimestamp(value: string): number {
  const ms = Date.parse(value)
  return Number.isFinite(ms) ? ms : 0
}

// 排序告警：严重（error）在前、提醒（warning）在后，同级按触发时间倒序、再按 kind 升序；不改原数组。
export function sortAlerts(alerts: readonly AIHealthAlert[]): AIHealthAlert[] {
  return [...alerts].sort((a, b) => {
    const sevDiff = (alertSeverity(a.kind) === 'error' ? 0 : 1) - (alertSeverity(b.kind) === 'error' ? 0 : 1)
    if (sevDiff !== 0) return sevDiff
    const timeDiff = alertTimestamp(b.triggered_at) - alertTimestamp(a.triggered_at)
    return timeDiff !== 0 ? timeDiff : a.kind.localeCompare(b.kind)
  })
}

const ERROR_KIND_LABELS: Record<string, string> = {
  timeout: '超时',
  validation: '参数校验',
  permission: '权限不足',
  forbidden: '权限不足',
  not_found: '未找到',
  conflict: '状态冲突',
  rule: '业务规则',
  rate_limit: '限流',
  network: '网络错误',
  upstream: '上游异常',
  internal: '内部错误',
  unknown: '其他'
}

// 格式化工具的主要错误类型：按次数降序、名称升序取前 maxKinds 项；没有错误写「—」。
export function formatToolErrorKinds(
  errorKinds: Record<string, number> | null | undefined,
  maxKinds = 3
): string {
  if (!errorKinds) return '—'
  const entries = Object.entries(errorKinds)
    .filter(([, count]) => Number.isFinite(count) && count > 0)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
  if (!entries.length) return '—'
  return entries
    .slice(0, maxKinds)
    .map(([kind, count]) => `${ERROR_KIND_LABELS[kind] ?? kind} ${formatCount(count)}`)
    .join(' · ')
}

// 排序工具表：calls 按调用量降序，errors 按报错数与报错率降序；不改原数组。
export function sortTools(
  tools: readonly AIHealthTool[],
  mode: AIHealthToolSortMode = 'calls'
): AIHealthTool[] {
  return [...tools].sort((a, b) => {
    if (mode === 'errors') {
      if (b.error_count !== a.error_count) return b.error_count - a.error_count
      const rateDiff = (toolErrorRate(b) ?? 0) - (toolErrorRate(a) ?? 0)
      if (rateDiff !== 0) return rateDiff
      if (b.calls !== a.calls) return b.calls - a.calls
      return a.tool_name.localeCompare(b.tool_name)
    }
    if (b.calls !== a.calls) return b.calls - a.calls
    if (b.error_count !== a.error_count) return b.error_count - a.error_count
    if (b.p95_ms !== a.p95_ms) return b.p95_ms - a.p95_ms
    return a.tool_name.localeCompare(b.tool_name)
  })
}

// 槽位命中构成条数据（ReportMix 最多五段）：把冲突与出错合并成第五段「冲突或出错」。
export function slotFillMixParts(slotfill: AIHealthSlotFill): { label: string, value: number }[] {
  const issues = Math.max(0, slotfill.conflict) + Math.max(0, slotfill.error)
  return [
    { label: '直接执行', value: slotfill.direct },
    { label: '生成草稿', value: slotfill.draft },
    { label: '需点选', value: slotfill.choice },
    { label: '缺信息', value: slotfill.missing },
    { label: '冲突或错误', value: issues }
  ].filter(p => p.value > 0)
}

// 顶上一段话结论（DESIGN.md 报表页「先说结论，再给明细」）。
export function aiHealthBrief(metrics: AIHealthMetrics): BriefPart[] {
  const { parts, say, bold } = briefWriter()
  const { execution: exec, slotfill, proactive, latency_and_cost: lc } = metrics

  say(`近 ${metrics.days} 天`)
  if (metrics.from && metrics.to) say(`（${metrics.from} 至 ${metrics.to}）`)

  const hasActivity = exec.chat_turns > 0
    || exec.drafts_total > 0
    || exec.direct_actions > 0
    || slotfill.total > 0
    || proactive.events_total > 0
    || proactive.reminders_sent > 0

  if (!hasActivity) {
    say('门店暂无 AI 对话、任务执行或主动服务记录。')
    return parts
  }

  if (exec.chat_turns > 0) {
    say('员工对话 ')
    bold(formatCount(exec.chat_turns))
    say(' 轮')
    if (lc.first_reply_p50_ms !== null) {
      say('，首字响应中位数 ')
      bold(formatLatencyMs(lc.first_reply_p50_ms))
      if (lc.first_reply_p95_ms !== null) {
        say('（95% 在 ')
        bold(formatLatencyMs(lc.first_reply_p95_ms))
        say(' 以内）')
      }
    }
    say('。')
  }

  const oneShot = slotFillOneShotRate(slotfill)
  if (oneShot !== null) {
    say('任务一次命中率 ')
    bold(formatPercent(oneShot), oneShot < 0.5 ? 'down' : undefined, 'one_shot_rate')
    say('（共 ')
    bold(formatCount(slotfill.total))
    say(' 次）。')
  }

  const appendDirect = (prefix: string, suffix: string) => {
    const undo = directUndoRate(exec)
    say(`${prefix}低风险直执 `)
    bold(formatCount(exec.direct_actions))
    say(' 次，撤回 ')
    bold(formatCount(exec.direct_undone), undo !== null && undo >= 0.3 ? 'down' : undefined)
    say(` 次（${formatPercent(undo)}）${suffix}`)
  }

  const confirm = draftConfirmRate(exec)
  if (confirm !== null) {
    say('起草 ')
    bold(formatCount(exec.drafts_total))
    say(' 张草稿，')
    bold(formatPercent(confirm), confirm < 0.5 ? 'down' : undefined, 'draft_confirm_rate')
    say(' 被确认')
    if (exec.direct_actions > 0) appendDirect('；', '')
    say('。')
  } else if (exec.direct_actions > 0) {
    appendDirect('', '。')
  }

  const actRate = reminderActionRate(proactive)
  if (actRate !== null) {
    say('主动发出 ')
    bold(formatCount(proactive.reminders_sent))
    say(' 条提醒，')
    bold(formatPercent(actRate), undefined, 'reminder_action_rate')
    say(' 已处理。')
  }

  say('估算模型花费 ')
  bold(formatCostYuan(lc.estimated_cost_yuan), undefined, 'estimated_cost_yuan')
  if (lc.daily_budget_used_pct !== null && Number.isFinite(lc.daily_budget_used_pct)) {
    say('，今日预算已用 ')
    bold(
      formatBudgetPct(lc.daily_budget_used_pct),
      lc.daily_budget_used_pct >= 80 ? 'down' : undefined,
      'daily_budget_used_pct'
    )
  }
  say('。')

  const oq = metrics.online_quality
  if (oq && oq.judged_turns > 0 && oq.avg_faithfulness !== null && oq.avg_relevancy !== null) {
    say('在线抽样评分 ')
    bold(formatCount(oq.judged_turns))
    say(' 次，平均忠实度 ')
    bold(formatPercent(oq.avg_faithfulness), oq.avg_faithfulness < 0.8 ? 'down' : undefined, 'online_faithfulness')
    say('、相关性 ')
    bold(formatPercent(oq.avg_relevancy), oq.avg_relevancy < 0.8 ? 'down' : undefined, 'online_relevancy')
    say('。')
  }

  return parts
}
