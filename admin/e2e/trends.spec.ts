import type { Page } from '@playwright/test'
import { expect, test } from '@playwright/test'
import { hire, login, owner } from './helpers'

// 行业趋势（工单 #641）：门店设置里维护关键词和公众号名单；报表页看简报、来源状态、关键词周趋势和公众号文章。
// e2e 环境没配趋势来源（功能「没开」）：名单增删和「没开」走真实后端，有简报的样子用模拟的接口数据看。

test('老板在门店设置里增删关键词和公众号', async ({ page }) => {
  const word = `e2e 奶茶色 ${Date.now() % 100000}`
  const account = `e2e 美业观察 ${Date.now() % 100000}`
  await login(page, owner.account, owner.password)
  await page.goto('/settings/trends')
  const lists = page.getByTestId('trend-lists')

  const keywords = lists.locator('[data-setting=trend_keywords]')
  await keywords.getByRole('textbox', { name: '新关键词' }).fill(word)
  await keywords.getByRole('button', { name: '添加', exact: true }).click()
  await expect(keywords.getByTestId('trend-list-row').filter({ hasText: word })).toBeVisible()

  const accounts = lists.locator('[data-setting=trend_accounts]')
  await accounts.getByRole('textbox', { name: '新公众号' }).fill(account)
  await accounts.getByRole('button', { name: '添加', exact: true }).click()
  await expect(accounts.getByTestId('trend-list-row').filter({ hasText: account })).toBeVisible()

  await page.reload()
  await expect(keywords.getByTestId('trend-list-row').filter({ hasText: word })).toBeVisible()
  await keywords.getByRole('button', { name: `删除 ${word}`, exact: true }).click()
  await expect(keywords.getByTestId('trend-list-row').filter({ hasText: word })).toHaveCount(0)
  await accounts.getByRole('button', { name: `删除 ${account}`, exact: true }).click()
  await expect(accounts.getByTestId('trend-list-row').filter({ hasText: account })).toHaveCount(0)
})

test('没有报表权限的人（发型师）打不开行业趋势报表', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/reports/trends')
  await expect(page).toHaveURL('/forbidden')
  await expect(page.getByTestId('trend-brief')).toHaveCount(0)
})

test('没配来源时报表页说「没开」', async ({ page }) => {
  await login(page, owner.account, owner.password)
  await page.goto('/reports/trends')
  await expect(page.getByText('行业趋势还没开')).toBeVisible()
  await expect(page.getByRole('link', { name: '去设置关键词和公众号' })).toHaveAttribute('href', '/settings/trends')
})

async function mockTrends(page: Page) {
  const week = (start: string, median: number) => ({ week_start: start, sample_count: 30, hot_count: 2, interaction_median: median, interaction_total: median * 30, top: [] })
  await page.route('**/api/ops/get_trend_overview', route => route.fulfill({
    json: {
      enabled: true, capped: false, month_calls: 40, monthly_limit: 400,
      brief: { week_start: '2026-11-30', created_at: '2026-12-07T01:00:00Z', body: '奶茶色在小红书上连涨三周，适合在朋友圈推一下染发套餐。\n抖音上「短发烫」持平。' },
      sources: [
        { platform: 'xiaohongshu', label: '小红书', status: 'ok', recent_errors: 0, last_called_at: '2026-12-06T14:05:00Z' },
        { platform: 'douyin', label: '抖音', status: 'login_expired', recent_errors: 3 },
        { platform: 'wechat', label: '公众号', status: 'ok', recent_errors: 0 }
      ]
    }
  }))
  await page.route('**/api/ops/get_trend_snapshot', route => route.fulfill({
    json: {
      week_start: '2026-11-30',
      keywords: [
        { keyword: '奶茶色', platform: 'xiaohongshu', signal: 'rising', median_change_percent: 35, top_share_percent: 20,
          this_week: { ...week('2026-11-30', 1200), top: [{ title: '今年冬天最火的奶茶色', url: 'https://example.com/post/1', interaction: 23000, published_at: '2026-12-02T08:00:00Z' }] } },
        { keyword: '短发烫', platform: 'douyin', signal: 'insufficient', top_share_percent: 0, this_week: { ...week('2026-11-30', 0), sample_count: 3, hot_count: 0 } }
      ],
      articles: [{ account: '美业观察', title: '冬季染发客单价怎么提', url: 'https://example.com/a/1', summary: '讲了三种搭配护理的做法。', published_at: '2026-12-03T02:00:00Z' }]
    }
  }))
  await page.route('**/api/ops/get_trend_series', route => route.fulfill({
    json: {
      keywords: [{ keyword: '奶茶色', platforms: [{ platform: 'xiaohongshu', weeks: [week('2026-11-16', 700), week('2026-11-23', 900), week('2026-11-30', 1200)] }] }]
    }
  }))
}

test('报表页显示最近一期简报、哪个来源要重新登录、关键词周趋势和公众号文章', async ({ page }) => {
  await mockTrends(page)
  await login(page, owner.account, owner.password)
  await page.goto('/reports')
  await page.getByRole('link', { name: /行业趋势/ }).first().click()
  await expect(page).toHaveURL('/reports/trends')

  await expect(page.getByTestId('trend-brief')).toContainText('奶茶色在小红书上连涨三周')
  const sources = page.getByTestId('trend-sources')
  await expect(sources).toContainText('抖音 的登录过期了')
  await expect(sources.locator('[data-platform=douyin]')).toContainText('要重新登录')
  await expect(sources.locator('[data-platform=xiaohongshu]')).toContainText('正常')

  const rising = page.locator('[data-keyword=奶茶色][data-platform=xiaohongshu]')
  await expect(rising.locator('[data-col=signal]')).toHaveText('在涨')
  await expect(rising.locator('[data-col=change]')).toHaveText('+35%')
  await expect(rising.getByTestId('report-spark')).toBeVisible()
  await expect(page.locator('[data-keyword=短发烫] [data-col=signal]')).toHaveText('样本太少')

  await expect(page.getByTestId('trend-top')).toContainText('今年冬天最火的奶茶色')
  await expect(page.getByTestId('trend-articles')).toContainText('冬季染发客单价怎么提')
})
