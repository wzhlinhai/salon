import { expect, test } from '@playwright/test'
import { hire, login, owner } from './helpers'

// AI 运行记录（工单 #462）：老板看门店 AI 的运行，员工只看自己的；点开看这一次的经过。

test('员工没有「门店的」，自己的还没有运行时是空的', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/ai-runs')
  await expect(page.getByTestId('runs-scope-store')).toHaveCount(0)
  await expect(page.getByText('还没有运行记录')).toBeVisible()
})

test('老板看门店的运行，翻页带上游标，点开看经过和存档全文', async ({ page }) => {
  const now = Date.now()
  const at = (minutes: number) => new Date(now - minutes * 60_000).toISOString()
  const run = (id: string, minutes: number, extra: object = {}) => ({
    id, created_at: at(minutes + 5), updated_at: at(minutes), subject: null, status: 'closed', waiting_for: null,
    events: { count: 1, kinds: ['periodic_due'], first_at: at(minutes + 5) }, last_error: null, plan: { total: 0, done: 0 },
    usage: { calls: 0, failures: 0, input_tokens: 0, cached_input_tokens: 0, output_tokens: 0, cache_hit_rate: null, estimated_cost: null }, ...extra
  })
  const failed = run('00000000-0000-4000-8000-000000000001', 1, {
    subject: { kind: 'aftersale', id: '00000000-0000-4000-8000-0000000000aa' }, status: 'waiting', waiting_for: '店长回话',
    events: { count: 2, kinds: ['aftersale_created', 'draft_resolved'], first_at: at(10) }, last_error: '模型超时', plan: { total: 3, done: 1 },
    usage: { calls: 3, failures: 1, input_tokens: 12000, cached_input_tokens: 8000, output_tokens: 450, cache_hit_rate: 0.6667, estimated_cost: '0.0050' }
  })
  const firstPage = [failed, ...Array.from({ length: 49 }, (_, i) => run(`00000000-0000-4000-8000-1${String(i).padStart(11, '0')}`, i + 2))]
  const older = run('00000000-0000-4000-8000-000000000999', 500, { events: { count: 1, kinds: ['request'], first_at: at(505) } })
  const listBodies: Record<string, unknown>[] = []
  await page.route('**/api/ops/list_ai_runs', async (route) => {
    const body = route.request().postDataJSON() as Record<string, unknown>
    listBodies.push(body)
    return route.fulfill({ json: body.before_id ? { runs: [older], has_more: false } : { runs: firstPage, has_more: true } })
  })
  await page.route('**/api/ops/get_ai_run', route => route.fulfill({
    json: {
      run: failed,
      events: [{ id: 'e1', kind: 'aftersale_created', status: 'failed', attempts: 3, created_at: at(10), done_at: null, last_error: '模型超时', payload: { aftersale_id: 'aa' } }],
      plan: [{ step: '查原单', status: 'done' }, { step: '问店长', status: 'in_progress' }, { step: '回顾客', status: 'pending' }],
      steps: [
        { role: 'user', text: '新售后单待审批', tool_calls: [], tool_call_id: '', archived: false },
        { role: 'assistant', text: '先查原单', tool_calls: [{ id: 'c1', name: 'get_order', arguments: '{"id":"o1"}' }], tool_call_id: '', archived: false },
        { role: 'tool', text: '原单开头一段', tool_calls: [], tool_call_id: 'c1', archived: true },
        { role: 'notice', text: '收尾核对没通过：还没问店长。', tool_calls: [], tool_call_id: '', archived: false }
      ],
      tool_calls: [{ tool_call_id: 'c1', name: 'get_order', failed: true, error: '找不到这张单' }],
      subruns: [{ parent_tool_call_id: 'c9', task: '查这位顾客近三个月的单', status: 'done', conclusion: '来过两次', created_at: at(8), updated_at: at(7) }],
      verify: { rejects: 1, last_reason: '还没问店长' }
    }
  }))
  await page.route('**/api/ops/get_ai_run_tool_result', route => route.fulfill({ json: { tool_call_id: 'c1', content: '原单全文：剪发 88 元' } }))

  await login(page, owner.account, owner.password)
  await page.goto('/ai-runs')
  await expect(page.getByTestId('runs-scope-store')).toHaveAttribute('aria-pressed', 'true')
  const list = page.getByTestId('runs-list')
  await expect(list.locator('[data-run]')).toHaveCount(50)
  const row = list.locator(`[data-run="${failed.id}"]`)
  await expect(row.getByTestId('run-title')).toHaveText('售后单 · 新售后单、草稿已处理')
  await expect(row.getByTestId('run-failed')).toBeVisible()
  await expect(row.getByTestId('run-status')).toHaveText('等待中')
  await expect(row.getByTestId('run-waiting')).toHaveText('等待：店长回话')
  await expect(row.getByTestId('run-meta')).toHaveText('2 个事件 · 计划 1/3 · ¥0.0050')

  await page.getByTestId('runs-more').click()
  await expect(list.locator('[data-run]')).toHaveCount(51)
  const last = firstPage.at(-1)!
  expect(listBodies.at(-1)).toMatchObject({ scope: 'store', before_id: last.id, before_updated_at: last.updated_at })
  await expect(page.getByTestId('runs-more')).toHaveCount(0)

  await row.getByRole('button').click()
  const detail = page.getByTestId('run-detail')
  await expect(detail.getByTestId('run-detail-status')).toHaveText('等待：店长回话')
  await expect(detail.getByTestId('run-detail-failure')).toHaveText('错误：模型超时')
  await expect(detail.getByTestId('run-detail-verify')).toHaveText('收尾校验未通过 1 次，最近一次：还没问店长')
  await expect(detail.getByTestId('run-detail-plan').locator('li')).toHaveCount(3)
  await expect(detail.getByTestId('run-detail-usage')).toHaveText('调了 3 次模型 · 输入 12,000 token（缓存命中 8,000） · 输出 450 token · ¥0.0050')
  await expect(detail.getByTestId('run-detail-tools')).toHaveText('用了 1 次工具，1 次失败')
  await expect(detail.getByTestId('run-call-failed')).toHaveText('失败')
  await expect(detail.getByTestId('run-step-failed')).toHaveText('失败')
  await detail.getByTestId('run-call-failed').click()
  await expect(detail.getByTestId('run-call-error')).toHaveText('找不到这张单')
  await expect(detail.getByTestId('run-detail-steps').locator('[data-step-role]')).toHaveCount(4)
  await expect(detail.locator('[data-step-role="notice"]')).toContainText('收尾核对没通过')
  await expect(detail.getByTestId('run-detail-subruns')).toContainText('来过两次')
  const tool = detail.locator('[data-step-role="tool"]')
  await expect(tool).toContainText('原单开头一段')
  await tool.getByTestId('run-step-full').click()
  await expect(tool).toContainText('原单全文：剪发 88 元')
  await expect(tool.getByTestId('run-step-full')).toHaveCount(0)
})

// 结束原因（工单 #495）：列表里非自然结束的写出来，上方按营业日列各结束原因的次数，只列出现过的原因。
test('老板看每次运行怎么结束的，以及最近 7 天的统计', async ({ page }) => {
  const now = new Date().toISOString()
  const run = (id: string, endReason: string | null) => ({
    id, created_at: now, updated_at: now, subject: null, status: 'closed', waiting_for: null,
    events: { count: 1, kinds: ['periodic_due'], first_at: now }, last_error: null, end_reason: endReason, plan: { total: 0, done: 0 },
    usage: { calls: 0, failures: 0, input_tokens: 0, cached_input_tokens: 0, output_tokens: 0, cache_hit_rate: null, estimated_cost: null }
  })
  const wrapped = run('00000000-0000-4000-8000-000000000101', 'wrap_up_time')
  const natural = run('00000000-0000-4000-8000-000000000102', 'natural')
  await page.route('**/api/ops/list_ai_runs', route => route.fulfill({ json: { runs: [wrapped, natural], has_more: false } }))
  await page.route('**/api/ops/ai_run_end_summary', route => route.fulfill({
    json: {
      days: [
        { day: '2026-11-27', reasons: {} },
        { day: '2026-11-28', reasons: { natural: 3, deadline: 1 } },
        { day: '2026-11-29', reasons: { natural: 5, wrap_up_time: 2 } }
      ]
    }
  }))
  await page.route('**/api/ops/get_ai_run', route => route.fulfill({
    json: { run: wrapped, events: [], plan: [], steps: [], subruns: [], verify: { rejects: 0, last_reason: null } }
  }))

  await login(page, owner.account, owner.password)
  await page.goto('/ai-runs')
  const list = page.getByTestId('runs-list')
  await expect(list.locator(`[data-run="${wrapped.id}"]`).getByTestId('run-meta')).toHaveText('1 个事件 · 接近时限收尾')
  await expect(list.locator(`[data-run="${natural.id}"]`).getByTestId('run-meta')).toHaveText('1 个事件')

  const ends = page.getByTestId('runs-ends')
  await expect(ends.locator('th')).toHaveText(['营业日', '自然结束', '接近时限收尾', '到达时限'])
  await expect(ends.locator('tbody tr').first()).toHaveAttribute('data-day', '2026-11-29')
  await expect(ends.locator('[data-day="2026-11-29"] [data-reason="wrap_up_time"]')).toHaveText('2')
  await expect(ends.locator('[data-day="2026-11-28"] [data-reason="deadline"]')).toHaveText('1')
  await expect(ends.locator('[data-day="2026-11-27"] [data-reason="natural"]')).toHaveText('0')

  await list.locator(`[data-run="${wrapped.id}"] button`).click()
  await expect(page.getByTestId('run-detail-end')).toHaveText('最近结束方式：接近时限收尾')
})
