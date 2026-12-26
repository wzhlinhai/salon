import { expect, test, type Page } from '@playwright/test'
import { loginOwner } from './fixtures/ui'

// 骨架第 5 步 5b：「今天」清单里的「今日回访」，复制话术，标已回访（选顾客的反应，工单 #421）或跳过，处理完的收起来。

const ids = {
  card: '00000000-0000-4000-8000-000000000001',
  lapsed: '00000000-0000-4000-8000-000000000002',
  stored: '00000000-0000-4000-8000-000000000003'
}

// 「帮约」「跳过」收在这条的 ··· 里。
async function more(page: Page, name: string, action: string) {
  await page.getByRole('button', { name: `${name} 的回访操作` }).click()
  await page.getByRole('menuitem', { name: action }).click()
}

function revisits() {
  return [
    { id: ids.card, customer_id: '00000000-0000-4000-8000-0000000000c1', customer_name: '王女士', reason: 'card_balance', script: '王女士，您卡内余额 3 次护理，这周来做一次吧？', status: 'open', days_since_last_visit: 20, remaining_count: 3, remaining_amount: null },
    { id: ids.lapsed, customer_id: '00000000-0000-4000-8000-0000000000c2', customer_name: '李先生', reason: 'lapsed', script: '李先生，好久没见，最近想修一下头发吗？', status: 'open', days_since_last_visit: 75, remaining_count: null, remaining_amount: null },
    { id: ids.stored, customer_id: '00000000-0000-4000-8000-0000000000c3', customer_name: '赵女士', reason: 'card_balance', script: '赵女士，您储值卡里还有余额，欢迎来做护理。', status: 'open', days_since_last_visit: 30, remaining_count: null, remaining_amount: '120.00' }
  ]
}

// 服务端的回访清单：标过的照标的状态返回。
async function serve(page: Page, items: ReturnType<typeof revisits>) {
  await page.route('**/api/ops/list_my_revisits', route => route.fulfill({ json: { items } }))
}

test('今日回访：复制话术，标已回访、跳过，都处理完写一句', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  const items = revisits()
  const marked: Array<{ id: string, status: string, reaction?: string }> = []
  await serve(page, items)
  await page.route('**/api/ops/mark_revisit', async (route) => {
    const body = route.request().postDataJSON() as { id: string, status: string, reaction?: string }
    marked.push(body)
    items.find(item => item.id === body.id)!.status = body.status
    return route.fulfill({ json: body })
  })

  // 大屏的台面右边就列着；窄屏没有右栏，页头写着还有几位，点了到清单。
  await loginOwner(page, '/')
  await expect(page.getByTestId('home-side').getByTestId('home-revisits').locator('[data-revisit]')).toHaveCount(3)
  await expect(page.getByTestId('home-revisits-left')).toHaveCount(0)
  await page.setViewportSize({ width: 820, height: 900 })
  await page.getByTestId('home-revisits-left').filter({ hasText: '待回访 3 位' }).click()
  const card = page.getByTestId('home-revisits')
  await expect(card.locator('[data-revisit]')).toHaveCount(3)
  const first = card.locator(`[data-revisit="${ids.card}"]`)
  await expect(first).toContainText('卡内余额 3 次')
  await expect(card.locator(`[data-revisit="${ids.lapsed}"]`)).toContainText('75 天未到店')
  await expect(card.locator(`[data-revisit="${ids.stored}"]`)).toContainText('储值余额 ¥120')

  await first.getByRole('button', { name: '复制话术' }).click()
  await expect(first.getByRole('button', { name: '已复制' })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(items[0]!.script)

  // 已回访先选顾客的反应；取消回到原来的按钮，什么都不发。
  await first.getByRole('button', { name: '已回访' }).click()
  await first.getByTestId('revisit-reactions').getByRole('button', { name: '取消' }).click()
  await expect(first.getByTestId('revisit-reactions')).toHaveCount(0)
  expect(marked).toEqual([])
  await first.getByRole('button', { name: '已回访' }).click()
  await first.getByRole('button', { name: '已预约' }).click()
  await expect(card.locator('[data-revisit]')).toHaveCount(2)
  await expect(card).toContainText('已处理 1')

  await more(page, '李先生', '跳过')
  const stored = card.locator(`[data-revisit="${ids.stored}"]`)
  await stored.getByRole('button', { name: '已回访' }).click()
  await stored.getByRole('button', { name: '未接通' }).click()
  await expect(card.getByText('今日回访已全部处理')).toBeVisible()
  await expect(card).toContainText('已处理 3')
  expect(marked).toEqual([
    { id: ids.card, status: 'done', reaction: 'booked' },
    { id: ids.lapsed, status: 'skipped' },
    { id: ids.stored, status: 'done', reaction: 'no_answer' }
  ])
})

test('别处已经处理过的回访：提示原因，照服务端收起来', async ({ page }) => {
  const items = revisits()
  await serve(page, items)
  await page.route('**/api/ops/mark_revisit', async (route) => {
    // 同一个人在另一台设备上已经标过。
    items[0]!.status = 'done'
    return route.fulfill({ status: 409, contentType: 'application/problem+json', json: { detail: '这条回访已经处理过' } })
  })

  await loginOwner(page, '/?view=list')
  const card = page.getByTestId('home-revisits')
  await more(page, '王女士', '跳过')
  await expect(page.getByText('这条回访已经处理过', { exact: true })).toBeVisible()
  await expect(card.locator(`[data-revisit="${ids.card}"]`)).toHaveCount(0)
  await expect(card).toContainText('已处理 1')
})

test('今天没有分到回访时，今天里不出这一块', async ({ page }) => {
  await serve(page, [])
  await loginOwner(page)
  const listed = page.waitForResponse('**/api/ops/list_my_revisits')
  await page.goto('/')
  await listed
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  await expect(page.getByTestId('home-revisits')).toHaveCount(0)
  await page.setViewportSize({ width: 820, height: 900 })
  await expect(page.getByTestId('home-revisits-left')).toHaveCount(0)
  await page.goto('/?view=list')
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  await expect(page.getByTestId('home-revisits')).toHaveCount(0)
})
