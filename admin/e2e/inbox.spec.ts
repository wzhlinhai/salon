import { expect, test, type Page } from '@playwright/test'
import { api, apiLogin, hire, login, owner, uniqueSuffix } from './helpers'

const NOW_ID = '0195b000-0000-7000-8000-000000000001'
const READ_ID = '0195b000-0000-7000-8000-000000000002'
const REPLY_ID = '0195b000-0000-7000-8000-000000000003'
const COUPON_ID = '0195b000-0000-7000-8000-0000000000aa'
const DIGEST_ID = '0195b000-0000-7000-8000-000000000004'
const EVENT_ID = '0195b000-0000-7000-8000-0000000000ee'
const WEEKLY_ID = '0195b000-0000-7000-8000-000000000006'

interface Row { id: string, tier: string, subject_kind: string, subject_id: string, body: string, sent_at: string, read_at: string | null }

function reminders(): { unread_count: number, items: (Row & { replies: Row[], notifications: Row[] })[] } {
  const sentAt = new Date(Date.now() - 10 * 60_000).toISOString()
  return {
    unread_count: 2,
    items: [
      {
        id: NOW_ID, tier: 'now', subject_kind: 'coupon_redemption', subject_id: COUPON_ID,
        body: '美团券核销 30 分钟了还没关联单据，离撤销时限还有 15 分钟。', sent_at: sentAt, read_at: null,
        replies: [{ id: REPLY_ID, tier: 'now', subject_kind: 'coupon_redemption', subject_id: COUPON_ID, body: '还差 5 分钟到撤销时限。', sent_at: sentAt, read_at: null }],
        notifications: []
      },
      {
        id: READ_ID, tier: 'daily', subject_kind: 'coupon_redemption', subject_id: COUPON_ID,
        body: '昨天有一张券关联晚了。', sent_at: sentAt, read_at: sentAt, replies: [], notifications: []
      }
    ]
  }
}

type Route = Parameters<Parameters<Page['route']>[1]>[0]

// 待处理把草稿和提醒合在一起算数；提醒的测试默认没有草稿，免得库里别的草稿混进计数。
async function withoutDrafts(page: Page) {
  await page.route('**/api/ops/list_drafts', route => route.fulfill({ json: { drafts: [] } }))
}

// mark 返回 true 表示后端存上了，之后的读取返回已读。
async function withReminders(page: Page, mark: (route: Route) => Promise<boolean>, shape: (body: ReturnType<typeof reminders>) => void = () => {}) {
  const sent: string[] = []
  let read = false
  await withoutDrafts(page)
  await page.route('**/api/ops/list_my_reminders', async (route) => {
    const body = reminders()
    shape(body)
    if (read) {
      body.unread_count = 0
      body.items[0]!.read_at = body.items[0]!.sent_at
      for (const row of [...body.items[0]!.replies, ...body.items[0]!.notifications]) row.read_at = body.items[0]!.sent_at
    }
    await route.fulfill({ json: body })
  })
  await page.route('**/api/ops/mark_my_reminder_read', async (route) => {
    sent.push(route.request().postDataJSON().id)
    if (await mark(route)) read = true
  })
  return sent
}

test('待处理：侧栏写要处理的件数，首页列出，「知道了」后计数清掉、移进已看过', async ({ page }) => {
  const sent = await withReminders(page, async (route) => {
    await route.fulfill({ json: { id: route.request().postDataJSON().id } })
    return true
  })
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)

  const nav = page.getByTestId('inbox-nav')
  await expect(nav.getByTestId('inbox-count')).toHaveText('1 件要处理')
  const home = page.getByTestId('home-inbox')
  // 有后续时首页写最新的那句。
  await expect(home).toContainText('还差 5 分钟到撤销时限。')
  await expect(home).toContainText('要马上处理')
  await expect(home).not.toContainText('昨天有一张券关联晚了')

  await home.getByRole('link', { name: /还差 5 分钟/ }).click()
  await expect(page).toHaveURL(/\/inbox$/)
  await expect(page.getByRole('heading', { level: 1, name: '待处理' })).toBeVisible()
  const item = page.getByTestId('inbox-reminders').locator(`[data-reminder="${NOW_ID}"]`)
  await expect(item).toContainText('没看过')
  await expect(item).toContainText('还差 5 分钟到撤销时限。')
  // 发型师没有收银权限，不给「去收银关联」。
  await expect(item.getByRole('link', { name: '去收银关联' })).toHaveCount(0)
  // 看过的收在折叠的「已看过」里，没有「知道了」。
  const seen = page.getByTestId('inbox-seen')
  await expect(seen.locator(`[data-reminder="${READ_ID}"]`)).toBeHidden()
  await seen.locator('summary').click()
  await expect(seen.locator(`[data-reminder="${READ_ID}"]`)).toContainText('昨天有一张券关联晚了')
  await expect(seen.locator(`[data-reminder="${READ_ID}"]`).getByRole('button', { name: '知道了' })).toHaveCount(0)

  await item.getByRole('button', { name: '知道了' }).click()
  await expect(page.getByTestId('inbox-reminders')).toHaveCount(0)
  await expect(seen.locator(`[data-reminder="${NOW_ID}"]`)).not.toContainText('没看过')
  await expect(nav.getByTestId('inbox-count')).toHaveCount(0)
  expect(sent).toEqual([NOW_ID])

  await page.goto('/')
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  await expect(page.getByTestId('home-inbox')).toHaveCount(0)
})

test('待处理：提醒没存上时退回没看过并提示；能收银的人看得到「去收银关联」', async ({ page }) => {
  await withReminders(page, async (route) => {
    await route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ detail: '已读没存上' }) })
    return false
  })
  const cashier = await hire('店长')
  await login(page, cashier.account, cashier.password)
  await page.goto('/inbox')
  const item = page.locator(`[data-reminder="${NOW_ID}"]`)
  await expect(item.getByRole('link', { name: '去收银关联' })).toHaveAttribute('href', '/cashier')
  await item.getByRole('button', { name: '知道了' }).click()
  await expect(page.getByText('已读没存上', { exact: true })).toBeVisible()
  await expect(item).toContainText('没看过')
  await expect(page.getByTestId('inbox-nav').getByTestId('inbox-count')).toHaveText('1 件要处理')
})

test('待处理：没有草稿也没有提醒时写一句，首页不出这一块', async ({ page }) => {
  await withoutDrafts(page)
  await page.route('**/api/ops/list_my_reminders', route => route.fulfill({ json: { unread_count: 0, items: [] } }))
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  await expect(page.getByTestId('home-inbox')).toHaveCount(0)
  await expect(page.getByTestId('inbox-nav').getByTestId('inbox-count')).toHaveCount(0)
  await page.goto('/inbox')
  await expect(page.getByText('没有要处理的事')).toBeVisible()
})

test('待处理：提醒父条看过、后续没看过，这件事仍算没看过', async ({ page }) => {
  await withReminders(page, async (route) => {
    await route.fulfill({ json: { id: route.request().postDataJSON().id } })
    return true
  }, (body) => {
    body.items[0]!.read_at = body.items[0]!.sent_at
  })
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await expect(page.getByTestId('inbox-nav').getByTestId('inbox-count')).toHaveText('1 件要处理')
  await page.goto('/inbox')
  const item = page.locator(`[data-reminder="${NOW_ID}"]`)
  await expect(item).toContainText('没看过')
  await item.getByRole('button', { name: '知道了' }).click()
  await expect(item).not.toContainText('没看过')
})

for (const missing of ['order.create', 'groupbuy.redeem']) {
  test(`待处理：缺 ${missing} 的人看不到「去收银关联」`, async ({ page }) => {
    await withReminders(page, async () => false)
    await page.route('**/api/ops/get_me', async (route) => {
      const response = await route.fetch()
      const me = await response.json()
      me.permissions = me.permissions.filter((p: { permission: string }) => p.permission !== missing)
      await route.fulfill({ response, json: me })
    })
    const manager = await hire('店长')
    await login(page, manager.account, manager.password)
    await page.goto('/inbox')
    const item = page.locator(`[data-reminder="${NOW_ID}"]`)
    await expect(item.getByRole('button', { name: '知道了' })).toBeVisible()
    await expect(item.getByRole('link', { name: '去收银关联' })).toHaveCount(0)
  })
}

test('待处理：当日汇总是一条，带上的原通知折叠在下面，「知道了」一起标掉', async ({ page }) => {
  const sent = await withReminders(page, async (route) => {
    await route.fulfill({ json: { id: route.request().postDataJSON().id } })
    return true
  }, (body) => {
    const sentAt = body.items[0]!.sent_at
    body.unread_count = 1
    body.items = [{
      id: DIGEST_ID, tier: 'daily', subject_kind: 'digest', subject_id: EVENT_ID,
      body: '昨日日结现金差 -18.00；另有 2 张券未关联单据。', sent_at: sentAt, read_at: null, replies: [],
      notifications: [
        { id: NOW_ID, tier: 'daily', subject_kind: 'coupon_redemption', subject_id: COUPON_ID, body: '这张券还没关联单据', sent_at: sentAt, read_at: null },
        { id: READ_ID, tier: 'daily', subject_kind: 'coupon_redemption', subject_id: COUPON_ID, body: '这张券也还没关联单据', sent_at: sentAt, read_at: null }
      ]
    }, {
      id: WEEKLY_ID, tier: 'weekly', subject_kind: 'digest', subject_id: EVENT_ID,
      body: '本周有 1 张券还没关联。', sent_at: sentAt, read_at: sentAt, replies: [], notifications: []
    }]
  })
  const manager = await hire('店长')
  await login(page, manager.account, manager.password)

  const home = page.getByTestId('home-inbox')
  await expect(home).toContainText('当日汇总')
  await expect(home).toContainText('昨日日结现金差 -18.00')
  await expect(home).not.toContainText('要马上处理')

  await page.goto('/inbox')
  const item = page.locator(`[data-reminder="${DIGEST_ID}"]`)
  await expect(item).toContainText('当日汇总')
  await expect(page.locator(`[data-reminder="${WEEKLY_ID}"]`)).toContainText('本周汇总')
  // 没带通知的汇总不出折叠。
  await expect(page.locator(`[data-reminder="${WEEKLY_ID}"]`).getByTestId('digest-notifications')).toHaveCount(0)
  const notes = item.getByTestId('digest-notifications')
  await expect(notes.locator('summary')).toHaveText('看原通知（2 条）')
  await expect(notes.getByText('这张券也还没关联单据')).toBeHidden()
  await notes.locator('summary').click()
  await expect(notes.getByText('这张券也还没关联单据')).toBeVisible()
  // 带上的通知里有团购券，能收银的人看得到入口。
  await expect(item.getByRole('link', { name: '去收银关联' })).toHaveAttribute('href', '/cashier')

  await item.getByRole('button', { name: '知道了' }).click()
  await expect(item).not.toContainText('没看过')
  await expect(page.getByTestId('inbox-nav').getByTestId('inbox-count')).toHaveCount(0)
  expect(sent).toEqual([DIGEST_ID])
})

interface DraftRow { id: string, status: string, initiator: string, reminder_id: string | null, can_confirm: boolean, summary: string }

// 老板用接口起草一张新建项目分类的草稿，模拟员工收件箱运行里 AI 因为提醒起的草。
async function realDraft() {
  const token = await apiLogin(owner.account, owner.password)
  const name = `分类${uniqueSuffix()}`
  const draft = await api<DraftRow>(token, 'create_draft', {
    operation: 'create_item_category',
    params: { name },
    utterance: '券没关联，先把分类建上',
    summary: `新建项目分类「${name}」`
  })
  return { token, name, draft }
}

test('待处理：提醒带出的草稿和提醒合成一条放在「要你确认」，草稿不重复出现，确认后提醒回到「提醒」', async ({ page }) => {
  await withReminders(page, async () => false)
  const { draft } = await realDraft()
  // 只给这一张草稿，并标上它关联的提醒；确认后照后端真实状态返回。
  await page.route('**/api/ops/list_drafts', async (route) => {
    const response = await route.fetch()
    const body = await response.json() as { drafts: DraftRow[] }
    body.drafts = body.drafts.filter(row => row.id === draft.id).map(row => ({ ...row, reminder_id: NOW_ID }))
    await route.fulfill({ response, json: body })
  })
  await login(page, owner.account, owner.password)

  // 合成的一条只按草稿算：一张能确认的草稿 = 1，这条提醒不另算。
  const count = page.getByTestId('inbox-nav').getByTestId('inbox-count')
  await expect(count).toHaveText('1 件要处理')
  await page.goto('/inbox')
  const merged = page.getByTestId('inbox-confirm').locator(`[data-reminder="${NOW_ID}"]`)
  await expect(merged).toContainText('还差 5 分钟到撤销时限。')
  const card = merged.locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]`)
  await expect(card).toBeVisible()
  await expect(page.locator(`[data-testid="draft-card"][data-draft-id="${draft.id}"]:visible`)).toHaveCount(1)
  await expect(page.getByTestId('inbox-reminders')).toHaveCount(0)

  await card.getByTestId('draft-confirm').click()
  await expect(page.getByTestId('inbox-confirm')).toHaveCount(0)
  await expect(page.getByTestId('inbox-reminders').locator(`[data-reminder="${NOW_ID}"]`)).toContainText('没看过')
  await expect(count).toHaveText('1 件要处理')
})

test('待处理：等店长确认的草稿不计数；挂在提醒下的写成一行，没挂的列在「我起草的」', async ({ page }) => {
  await withReminders(page, async () => false)
  const stylist = await hire('发型师')
  const attached = await realDraft()
  const loose = await realDraft()
  // 发型师看到的是自己起草、自己确认不了的两张：一张挂在没看过的提醒下，一张没挂。
  await page.route('**/api/ops/list_drafts', async (route) => {
    const { drafts } = await api<{ drafts: DraftRow[] }>(attached.token, 'list_drafts', {})
    const mine = drafts
      .filter(row => row.id === attached.draft.id || row.id === loose.draft.id)
      .map(row => ({ ...row, initiator: stylist.id, can_confirm: false, reminder_id: row.id === attached.draft.id ? NOW_ID : null }))
    await route.fulfill({ json: { drafts: mine } })
  })
  await login(page, stylist.account, stylist.password)

  await expect(page.getByTestId('inbox-nav').getByTestId('inbox-count')).toHaveText('1 件要处理')
  await expect(page.getByTestId('home-inbox')).toContainText('等店长确认')
  await page.goto('/inbox')
  await expect(page.getByTestId('inbox-confirm')).toHaveCount(0)
  const reminder = page.getByTestId('inbox-reminders').locator(`[data-reminder="${NOW_ID}"]`)
  await expect(reminder.getByTestId('reminder-waiting-drafts')).toContainText(attached.name)
  await expect(reminder.getByTestId('reminder-waiting-drafts')).toContainText('等店长确认')
  const mine = page.getByTestId('inbox-mine')
  await expect(mine.locator(`[data-draft-id="${loose.draft.id}"]`)).toBeVisible()
  await expect(mine.locator(`[data-draft-id="${attached.draft.id}"]`)).toHaveCount(0)
})

test('待处理：门店 AI 交办给本人的事在提醒里处理，选项和「办好了」带说明提交，处理完收起入口', async ({ page }) => {
  const REVIEW_ID = '0195b000-0000-7000-8000-0000000000f1'
  const INFORM_ID = '0195b000-0000-7000-8000-0000000000f2'
  const answered = new Set<string>()
  const sent: Array<{ id: string, choice?: string, note?: string }> = []
  await withReminders(page, async () => false, (body) => {
    const [now, read] = body.items as Array<Row & { request?: { id: string, kind: string, options: string[] } }>
    if (!answered.has(INFORM_ID)) now!.request = { id: INFORM_ID, kind: 'inform', options: [] }
    if (!answered.has(REVIEW_ID)) read!.request = { id: REVIEW_ID, kind: 'review', options: ['approved', 'rejected'] }
  })
  await page.route('**/api/ops/answer_my_request', async (route) => {
    const body = route.request().postDataJSON() as { id: string, choice?: string, note?: string }
    sent.push(body)
    answered.add(body.id)
    await route.fulfill({ json: { id: body.id, status: 'answered' } })
  })

  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  // 父条看过了、交办还没处理：仍在「提醒」里，和没看过的一起计数。
  const reminderGroup = page.getByTestId('inbox-reminders')
  await expect(reminderGroup.getByTestId('reminder-request')).toHaveCount(2)
  await expect(page.getByTestId('inbox-count')).toContainText('2')

  const review = reminderGroup.locator(`[data-reminder="${READ_ID}"]`).getByTestId('reminder-request')
  await expect(review).toContainText('要你审批')
  await review.getByLabel('说明').fill('  顾客同意改约周六  ')
  await review.getByRole('button', { name: '同意', exact: true }).click()
  await expect(page.locator(`[data-reminder="${READ_ID}"]`).getByTestId('reminder-request')).toHaveCount(0)
  // 处理完、又看过了，收进「已看过」，计数只剩没看过的那件。
  await expect(page.getByTestId('inbox-seen')).toContainText('昨天有一张券关联晚了。')
  await expect(page.getByTestId('inbox-count')).toContainText('1')

  const inform = reminderGroup.locator(`[data-reminder="${NOW_ID}"]`).getByTestId('reminder-request')
  await inform.getByRole('button', { name: '办好了' }).click()
  await expect(page.getByTestId('reminder-request')).toHaveCount(0)
  expect(sent).toEqual([
    { id: REVIEW_ID, choice: 'approved', note: '顾客同意改约周六' },
    { id: INFORM_ID }
  ])
})

test('待处理：交办在别处已经处理过，提示原因并收起入口', async ({ page }) => {
  const REVIEW_ID = '0195b000-0000-7000-8000-0000000000f3'
  let closed = false
  await withReminders(page, async () => false, (body) => {
    if (!closed) (body.items[1] as Row & { request?: unknown }).request = { id: REVIEW_ID, kind: 'review', options: ['approved', 'rejected'] }
  })
  await page.route('**/api/ops/answer_my_request', async (route) => {
    closed = true
    await route.fulfill({ status: 409, contentType: 'application/problem+json', json: { detail: '这条交办已经处理过了' } })
  })

  await login(page, owner.account, owner.password)
  await page.goto('/inbox')
  await page.getByTestId('reminder-request').getByRole('button', { name: '不同意' }).click()
  await expect(page.getByText('这条交办已经处理过了', { exact: true })).toBeVisible()
  await expect(page.getByTestId('reminder-request')).toHaveCount(0)
})
