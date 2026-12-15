import { describe, expect, it, vi } from 'vitest'
import {
  type AIHealthAlert,
  type AIHealthMetrics,
  type AIHealthTool,
  aiHealthBrief,
  alertKindLabel,
  alertSeverity,
  cacheHitRate,
  calcRate,
  directUndoRate,
  draftConfirmRate,
  fetchAIHealthMetrics,
  formatBudgetPct,
  formatContextUtilPct,
  formatCostYuan,
  formatCount,
  formatLatencyMs,
  formatPercent,
  formatTokens,
  formatToolErrorKinds,
  proactiveRunSuccessRate,
  reminderActionRate,
  slotFillMixParts,
  slotFillOneShotRate,
  sortAlerts,
  sortTools,
  toolErrorRate,
  toolSuccessRate
} from '~/utils/aiHealth'

function sampleMetrics(overrides: Partial<AIHealthMetrics> = {}): AIHealthMetrics {
  return {
    days: 7,
    from: '2026-12-08',
    to: '2026-12-14',
    execution: {
      chat_turns: 120,
      drafts_total: 40,
      drafts_confirmed: 28,
      drafts_confirmed_modified: 4,
      drafts_rejected: 5,
      drafts_expired: 3,
      direct_actions: 20,
      direct_undone: 2
    },
    slotfill: {
      total: 50,
      direct: 20,
      draft: 20,
      choice: 5,
      missing: 3,
      conflict: 1,
      error: 1,
      one_shot_rate: 0.8
    },
    tools: [],
    proactive: {
      events_total: 30,
      runs_succeeded: 27,
      runs_failed: 3,
      reminders_sent: 16,
      reminders_acted: 12,
      backlog_pending: 0,
      dead_letter_failed: 0
    },
    latency_and_cost: {
      first_reply_p50_ms: 820,
      first_reply_p90_ms: 1500,
      first_reply_p95_ms: 2150,
      total_p50_ms: 2400,
      total_p95_ms: 5600,
      input_tokens: 120_000,
      cache_hit_tokens: 90_000,
      output_tokens: 15_000,
      cache_hit_rate: 0.75,
      estimated_cost_yuan: 6.42,
      daily_budget_used_pct: 42
    },
    online_quality: {
      sampled_turns: 0,
      judged_turns: 0,
      avg_faithfulness: null,
      avg_relevancy: null,
      loop_rate: 0,
      avg_context_utilization_pct: 0,
      daily_trend: []
    },
    active_alerts: [],
    ...overrides
  }
}

describe('rate calculations & 0-denominator edge cases', () => {
  it('calcRate returns null for 0, negative, or non-finite denominators', () => {
    expect(calcRate(5, 0)).toBeNull()
    expect(calcRate(0, 0)).toBeNull()
    expect(calcRate(5, -10)).toBeNull()
    expect(calcRate(Number.NaN, 10)).toBeNull()
    expect(calcRate(5, Number.POSITIVE_INFINITY)).toBeNull()
    expect(calcRate(3, 10)).toBeCloseTo(0.3)
  })

  it('slotFillOneShotRate handles zero total and falls back when one_shot_rate is invalid', () => {
    expect(slotFillOneShotRate({
      total: 0, direct: 0, draft: 0, choice: 0, missing: 0, conflict: 0, error: 0, one_shot_rate: 0
    })).toBeNull()

    expect(slotFillOneShotRate({
      total: 20, direct: 10, draft: 6, choice: 2, missing: 2, conflict: 0, error: 0, one_shot_rate: 0.8
    })).toBe(0.8)

    expect(slotFillOneShotRate({
      total: 10, direct: 4, draft: 3, choice: 3, missing: 0, conflict: 0, error: 0, one_shot_rate: Number.NaN
    })).toBeCloseTo(0.7)
  })

  it('draftConfirmRate includes modified confirmations and returns null at 0 drafts', () => {
    const base = sampleMetrics().execution
    expect(draftConfirmRate(base)).toBeCloseTo(0.8)
    expect(draftConfirmRate({ ...base, drafts_total: 0, drafts_confirmed: 0, drafts_confirmed_modified: 0 })).toBeNull()
  })

  it('directUndoRate, reminderActionRate, proactiveRunSuccessRate, tool rates, and cacheHitRate handle 0 denominators', () => {
    const m = sampleMetrics()
    expect(directUndoRate(m.execution)).toBeCloseTo(0.1)
    expect(directUndoRate({ ...m.execution, direct_actions: 0, direct_undone: 0 })).toBeNull()

    expect(reminderActionRate(m.proactive)).toBeCloseTo(0.75)
    expect(reminderActionRate({ ...m.proactive, reminders_sent: 0, reminders_acted: 0 })).toBeNull()

    expect(proactiveRunSuccessRate(m.proactive)).toBeCloseTo(0.9)
    expect(proactiveRunSuccessRate({ ...m.proactive, runs_succeeded: 0, runs_failed: 0 })).toBeNull()

    const zeroTool: AIHealthTool = { tool_name: 'noop', calls: 0, ok_count: 0, error_count: 0, p50_ms: 0, p95_ms: 0, error_kinds: {} }
    expect(toolSuccessRate(zeroTool)).toBeNull()
    expect(toolErrorRate(zeroTool)).toBeNull()
    expect(toolSuccessRate({ ...zeroTool, calls: 20, ok_count: 17, error_count: 3 })).toBeCloseTo(0.85)
    expect(toolErrorRate({ ...zeroTool, calls: 20, ok_count: 17, error_count: 3 })).toBeCloseTo(0.15)

    expect(cacheHitRate(m.latency_and_cost)).toBe(0.75)
    expect(cacheHitRate({ ...m.latency_and_cost, input_tokens: 0, cache_hit_tokens: 0, cache_hit_rate: 0 })).toBeNull()
  })
})

describe('formatting helpers', () => {
  it('formatPercent formats ratios and guards nullish/NaN', () => {
    expect(formatPercent(null)).toBe('—')
    expect(formatPercent(undefined)).toBe('—')
    expect(formatPercent(Number.NaN)).toBe('—')
    expect(formatPercent(0)).toBe('0%')
    expect(formatPercent(0.856)).toBe('86%')
    expect(formatPercent(0.856, 1)).toBe('85.6%')
    expect(formatPercent(1)).toBe('100%')
  })

  it('formatBudgetPct distinguishes unlimited (null) from 0%', () => {
    expect(formatBudgetPct(null)).toBe('未设上限')
    expect(formatBudgetPct(undefined)).toBe('未设上限')
    expect(formatBudgetPct(-1)).toBe('未设上限')
    expect(formatBudgetPct(0)).toBe('0%')
    expect(formatBudgetPct(82.4)).toBe('82%')
    expect(formatBudgetPct(104.8)).toBe('105%')
  })

  it('formatContextUtilPct formats context utilization cleanly', () => {
    expect(formatContextUtilPct(null)).toBe('—')
    expect(formatContextUtilPct(-1)).toBe('—')
    expect(formatContextUtilPct(0)).toBe('0%')
    expect(formatContextUtilPct(0.42)).toBe('0.4%')
    expect(formatContextUtilPct(5.36)).toBe('5.4%')
    expect(formatContextUtilPct(42.7)).toBe('43%')
  })

  it('formatLatencyMs switches cleanly between ms and seconds', () => {
    expect(formatLatencyMs(null)).toBe('—')
    expect(formatLatencyMs(-5)).toBe('—')
    expect(formatLatencyMs(0)).toBe('0 ms')
    expect(formatLatencyMs(420.4)).toBe('420 ms')
    expect(formatLatencyMs(999)).toBe('999 ms')
    expect(formatLatencyMs(1000)).toBe('1.0 秒')
    expect(formatLatencyMs(2360)).toBe('2.4 秒')
  })

  it('formatCount, formatTokens, and formatCostYuan format numbers cleanly', () => {
    expect(formatCount(null)).toBe('—')
    expect(formatCount(12345)).toBe('12,345')

    expect(formatTokens(null)).toBe('—')
    expect(formatTokens(3200)).toBe('3,200')
    expect(formatTokens(125_000)).toBe('12.5 万')

    expect(formatCostYuan(null)).toBe('—')
    expect(formatCostYuan('')).toBe('—')
    expect(formatCostYuan(0)).toBe('¥0')
    expect(formatCostYuan(0.003)).toBe('<¥0.01')
    expect(formatCostYuan(6.4)).toBe('¥6.40')
    expect(formatCostYuan('1234.5')).toBe('¥1,234.50')
  })

  it('formatToolErrorKinds maps known keys, sorts by count desc then key asc, and limits output', () => {
    expect(formatToolErrorKinds(null)).toBe('—')
    expect(formatToolErrorKinds({})).toBe('—')
    expect(formatToolErrorKinds({ timeout: 0 })).toBe('—')
    expect(formatToolErrorKinds({
      validation: 2,
      timeout: 5,
      custom_err: 2,
      internal: 1
    }, 3)).toBe('超时 5 · custom_err 2 · 参数校验 2')
  })

  it('slotFillMixParts merges conflict+error and omits zero segments', () => {
    const parts = slotFillMixParts({
      total: 10, direct: 5, draft: 3, choice: 0, missing: 0, conflict: 1, error: 1, one_shot_rate: 0.8
    })
    expect(parts).toEqual([
      { label: '直接执行', value: 5 },
      { label: '生成草稿', value: 3 },
      { label: '冲突或出错', value: 2 }
    ])
  })
})

describe('alert & tool sorting and labels', () => {
  it('labels known alerts, tool_errors prefix, and unknown kinds with proper severity', () => {
    expect(alertKindLabel('spend_100')).toBe('今日 AI 额度已用完')
    expect(alertSeverity('spend_100')).toBe('error')

    expect(alertKindLabel('spend_80')).toBe('今日 AI 花费接近上限')
    expect(alertSeverity('spend_80')).toBe('warning')

    expect(alertKindLabel('slotfill_low_hit_rate')).toBe('任务一次命中率偏低')
    expect(alertSeverity('slotfill_low_hit_rate')).toBe('warning')

    expect(alertKindLabel('direct_undo_spike')).toBe('直执撤回偏多')
    expect(alertSeverity('direct_undo_spike')).toBe('error')

    expect(alertKindLabel('tool_errors:create_booking')).toBe('工具 create_booking 报错偏多')
    expect(alertSeverity('tool_errors:create_booking')).toBe('error')

    expect(alertKindLabel('online_faithfulness_drop')).toBe('回答忠实度下降')
    expect(alertSeverity('online_faithfulness_drop')).toBe('warning')
    expect(alertKindLabel('online_relevancy_drop')).toBe('回答相关性下降')
    expect(alertSeverity('online_relevancy_drop')).toBe('warning')
    expect(alertKindLabel('online_loop_spike')).toBe('工具重复循环偏高')
    expect(alertSeverity('online_loop_spike')).toBe('warning')

    expect(alertKindLabel('new_custom_alert')).toBe('new_custom_alert')
    expect(alertSeverity('new_custom_alert')).toBe('warning')
  })

  it('sortAlerts orders errors before warnings, newest first, without mutating input', () => {
    const alerts: AIHealthAlert[] = [
      { kind: 'spend_80', triggered_at: '2026-12-14T10:00:00Z', detail: '80%' },
      { kind: 'failed_events', triggered_at: '2026-12-14T08:00:00Z', detail: 'failed' },
      { kind: 'tool_errors:book', triggered_at: '2026-12-14T09:00:00Z', detail: 'book err' },
      { kind: 'answer_latency', triggered_at: '2026-12-14T11:00:00Z', detail: 'slow' }
    ]
    const sorted = sortAlerts(alerts)
    expect(sorted.map(a => a.kind)).toEqual([
      'tool_errors:book',
      'failed_events',
      'answer_latency',
      'spend_80'
    ])
    // Does not mutate original array
    expect(alerts[0]!.kind).toBe('spend_80')
  })

  it('sortTools supports calls and errors modes without mutating input', () => {
    const tools: AIHealthTool[] = [
      { tool_name: 'b_tool', calls: 100, ok_count: 98, error_count: 2, p50_ms: 40, p95_ms: 90, error_kinds: { timeout: 2 } },
      { tool_name: 'a_tool', calls: 30, ok_count: 20, error_count: 10, p50_ms: 120, p95_ms: 400, error_kinds: { validation: 10 } },
      { tool_name: 'c_tool', calls: 10, ok_count: 8, error_count: 2, p50_ms: 60, p95_ms: 150, error_kinds: { internal: 2 } }
    ]

    expect(sortTools(tools, 'calls').map(t => t.tool_name)).toEqual(['b_tool', 'a_tool', 'c_tool'])
    // In errors mode: a_tool (10 errors) first; between b_tool (2/100=2%) and c_tool (2/10=20%), c_tool has higher error rate.
    expect(sortTools(tools, 'errors').map(t => t.tool_name)).toEqual(['a_tool', 'c_tool', 'b_tool'])
    expect(tools[0]!.tool_name).toBe('b_tool')
  })
})

describe('aiHealthBrief', () => {
  const render = (metrics: AIHealthMetrics) => aiHealthBrief(metrics).map(p => p.text).join('')

  it('writes a quiet empty summary when there is no activity', () => {
    const empty = sampleMetrics({
      execution: {
        chat_turns: 0, drafts_total: 0, drafts_confirmed: 0, drafts_confirmed_modified: 0,
        drafts_rejected: 0, drafts_expired: 0, direct_actions: 0, direct_undone: 0
      },
      slotfill: { total: 0, direct: 0, draft: 0, choice: 0, missing: 0, conflict: 0, error: 0, one_shot_rate: 0 },
      proactive: { events_total: 0, runs_succeeded: 0, runs_failed: 0, reminders_sent: 0, reminders_acted: 0, backlog_pending: 0, dead_letter_failed: 0 }
    })
    expect(render(empty)).toContain('还没有 AI 对话、任务执行或主动服务记录')
  })

  it('summarizes KPIs and flags degraded rates with down tone', () => {
    const degraded = sampleMetrics({
      slotfill: { total: 20, direct: 3, draft: 5, choice: 6, missing: 4, conflict: 1, error: 1, one_shot_rate: 0.4 },
      latency_and_cost: {
        ...sampleMetrics().latency_and_cost,
        daily_budget_used_pct: 92
      }
    })
    const parts = aiHealthBrief(degraded)
    const text = parts.map(p => p.text).join('')
    expect(text).toContain('任务一次命中率 40%')
    expect(text).toContain('草稿，80% 被确认')
    expect(text).toContain('主动发出 16 条提醒，75% 已处理')
    expect(text).toContain('估算模型花费 ¥6.42，今日预算已用 92%')
    expect(parts.find(p => p.figure === 'one_shot_rate')?.tone).toBe('down')
    expect(parts.find(p => p.figure === 'daily_budget_used_pct')?.tone).toBe('down')
  })

  it('includes online quality summary and down tones when degraded', () => {
    const withOnline = sampleMetrics({
      online_quality: {
        sampled_turns: 20,
        judged_turns: 15,
        avg_faithfulness: 0.72,
        avg_relevancy: 0.88,
        loop_rate: 0.05,
        avg_context_utilization_pct: 18.5,
        daily_trend: []
      }
    })
    const parts = aiHealthBrief(withOnline)
    const text = parts.map(p => p.text).join('')
    expect(text).toContain('在线抽样评分 15 次，平均忠实度 72%、相关性 88%')
    expect(parts.find(p => p.figure === 'online_faithfulness')?.tone).toBe('down')
    expect(parts.find(p => p.figure === 'online_relevancy')?.tone).toBeUndefined()
  })
})

describe('fetchAIHealthMetrics', () => {
  it('posts { days } with Authorization header and normalizes response arrays', async () => {
    const payload = sampleMetrics()
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({
      ...payload,
      tools: null,
      active_alerts: null
    }), { status: 200, headers: { 'Content-Type': 'application/json' } }))

    const res = await fetchAIHealthMetrics(14, {
      baseUrl: 'http://localhost:8080/',
      token: 'secret-tok',
      fetchImpl: fetchMock as unknown as typeof fetch
    })

    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/api/ops/get_ai_health_metrics',
      expect.objectContaining({
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer secret-tok' },
        body: JSON.stringify({ days: 14 })
      })
    )
    expect(res.status).toBe(200)
    expect(res.data?.tools).toEqual([])
    expect(res.data?.active_alerts).toEqual([])
    expect(res.data?.online_quality.daily_trend).toEqual([])
  })

  it('calls onUnauthorized on 401 and returns error on network failure', async () => {
    const onUnauthorized = vi.fn()
    const unauthFetch = vi.fn(async () => new Response('', { status: 401 }))
    const r401 = await fetchAIHealthMetrics(7, {
      fetchImpl: unauthFetch as unknown as typeof fetch,
      onUnauthorized
    })
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
    expect(r401.status).toBe(401)
    expect(r401.data).toBeUndefined()

    const netFetch = vi.fn(async () => {
      throw new Error('offline')
    })
    const r503 = await fetchAIHealthMetrics(7, {
      fetchImpl: netFetch as unknown as typeof fetch
    })
    expect(r503.status).toBe(503)
    expect((r503.error as { detail?: string }).detail).toContain('网络连接失败')
  })
})
