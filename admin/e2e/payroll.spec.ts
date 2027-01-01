import { readFileSync } from 'node:fs'
import { expect, test, type Locator, type Page } from '@playwright/test'
import type { components } from '../app/utils/api'
import { yuanFixed } from '../app/utils/money'
import { createStaff, getBusinessDate, ownerToken } from './fixtures/seed'
import { abortOnce, deferred, expectTexts, holdOp, loginAs, loginOwner, previousMonth, pushRoute } from './fixtures/ui'
import { api, hire, menuAction, openNav, showMonth, uniqueSuffix } from './helpers'
import preparePayroll from './payroll.setup'

type Schema = components['schemas']

// 工资在员工页：名册一行写这个月的工资，锁月在名册的「更多」里；一个人的工资怎么加出来、底薪和加减项在员工详情。
const payrollFixturePath = new URL('../../.dev/payroll-e2e.json', import.meta.url)

function seedAdjustment(token: string, month: string, staffId: string, name: string, amount: string) {
  return api(token, 'add_payroll_adjustment', { month, staff_id: staffId, name, amount })
}

async function prepare(adjustments: [string, string][] = []) {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const staff = await createStaff(token, `工资${suffix}`, suffix)
  const today = await getBusinessDate(token)
  const month = today.slice(0, 7)
  for (const [name, amount] of adjustments) await seedAdjustment(token, month, staff.id, name, amount)
  return { token, staff, today, month }
}

async function secondMonth(token: string) {
  return (await api<Schema['PayrollMonthList']>(token, 'list_payroll_months', {})).entries[1]!.month
}

function label(month: string) {
  const [y, m] = month.split('-')
  return `${y}年${Number(m)}月`
}

// 名册上一个人这个月的工资。
function pay(page: Page, name: string) {
  return page.getByTestId('staff-row').filter({ has: page.getByText(name, { exact: true }) }).locator('td[data-col="total"]')
}

// 员工详情里工资的一行。
function part(page: Page, col: string) {
  return page.getByTestId('payroll-detail').locator(`[data-col="${col}"]`)
}

const payTotal = (page: Page) => page.getByTestId('pay-total')
const entryOf = (page: Page, name: string) => page.getByTestId('payroll-adjustment').filter({ hasText: name })
const moreButton = (page: Page) => page.getByRole('main').getByRole('button', { name: '更多', exact: true })
const lockAction = (page: Page) => menuAction(page, moreButton(page), '提前锁定工资')

async function adjustmentEditor(page: Page, name: string, amount: string, note?: string) {
  await page.getByRole('button', { name: '添加加减项', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '添加加减项', exact: true })
  await dialog.getByLabel('名称', { exact: true }).fill(name)
  await dialog.getByLabel('金额', { exact: true }).fill(amount)
  if (note !== undefined) await dialog.getByLabel('备注', { exact: true }).fill(note)
  return dialog
}

async function adjustment(page: Page, name: string, amount: string) {
  const dialog = await adjustmentEditor(page, name, amount, '工资测试备注')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function salaryEditor(page: Page, amount?: string) {
  await part(page, 'base_pay').getByRole('button', { name: /^(设置|修改)$/ }).click()
  const dialog = page.getByRole('dialog', { name: '设置底薪', exact: true })
  if (amount) await dialog.getByLabel('金额', { exact: true }).fill(amount)
  return dialog
}

function conflict(detail: string) {
  return { status: 409, contentType: 'application/problem+json', json: { detail } }
}

function rejectOnce(page: Page, op: string, detail: string) {
  return page.route(`**/api/ops/${op}`, route => route.fulfill(conflict(detail)), { times: 1 })
}

async function expectSubmitError(page: Page, button: Locator, message: string) {
  await button.click()
  await expect(page.getByText(message, { exact: true })).toBeVisible()
  await expect(button).toBeEnabled()
}

async function discardedResponse(page: Page) {
  // eslint-disable-next-line no-restricted-syntax -- 与提成、顾客用例一致：丢弃响应没有可观察变化，finished 不能确认页面回调已执行。
  await page.waitForTimeout(500)
}

async function finishOp(page: Page, op: string, release: () => void, opts: { match?: (body: Record<string, unknown>) => boolean, discard?: boolean } = {}) {
  const response = page.waitForResponse(r => r.url().endsWith(`/api/ops/${op}`) && (!opts.match || opts.match(r.request().postDataJSON())))
  release()
  await (await response).finished()
  if (opts.discard) await discardedResponse(page)
}

async function holdFallback(page: Page, op: string) {
  const ready = deferred()
  const gate = deferred()
  await page.route(`**/api/ops/${op}`, async (route) => {
    ready.resolve()
    await gate.promise
    // 交给先装好的工资表桩，不能从真实接口读取。
    await route.fallback()
  }, { times: 1 })
  return { ready: ready.promise, release: gate.resolve }
}

// 合计行等于各行工资之和。金额写成 ¥1,234.50、−¥50.00，零写「—」。
async function assertTotal(page: Page) {
  const list = page.getByTestId('staff-list')
  await expect(list).toBeVisible()
  const values = await list.getByTestId('staff-row').locator('td[data-col="total"]').allInnerTexts()
  const total = await list.getByTestId('payroll-totals').locator('td[data-col="total"]').innerText()
  const cents = (v: string) => {
    const t = v.trim()
    return t === '—' ? 0 : (/^[−-]/.test(t) ? -1 : 1) * Math.round(Number(t.replace(/[−\-¥,]/g, '')) * 100)
  }
  expect(cents(total)).toBe(values.reduce((sum, value) => sum + cents(value), 0))
}

test('老板设置底薪和加减项，名册合计跟着变', async ({ page }) => {
  const { staff, month } = await prepare()
  await loginOwner(page, `/staff/${staff.id}`)
  await expect(part(page, 'base_pay')).toContainText('未设置')
  const dialog = await salaryEditor(page)
  await expect(dialog).toContainText(`从 ${label(month)} 起执行`)
  await dialog.getByRole('radio', { name: '保底', exact: true }).click()
  await dialog.getByLabel('金额', { exact: true }).fill('3000')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await adjustment(page, '奖励', '200')
  await adjustment(page, '更正', '-50')
  await expect(part(page, 'base_pay')).toContainText('保底')
  await expect(part(page, 'base_pay')).toContainText('¥3,000.00')
  await expect(part(page, 'guarantee_top_up')).toContainText('¥3,000.00')
  await expect(entryOf(page, '奖励')).toContainText('+¥200.00')
  await expect(entryOf(page, '更正')).toContainText('−¥50.00')
  await expect(payTotal(page)).toHaveText('¥3,150.00')
  await entryOf(page, '更正').getByRole('button', { name: '删除', exact: true }).click()
  const confirmation = page.getByRole('dialog', { name: '删除加减项「更正」？', exact: true })
  await confirmation.getByRole('button', { name: '删除', exact: true }).click()
  await expect(entryOf(page, '更正')).toHaveCount(0)
  await expect(payTotal(page)).toHaveText('¥3,200.00')
  await page.goto('/staff')
  await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  await assertTotal(page)
})

test('加减项保存断网和拒绝后可以重试', async ({ page }) => {
  const { staff } = await prepare()
  await loginOwner(page, `/staff/${staff.id}`)
  const dialog = await adjustmentEditor(page, '重试', '0')
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  await expectSubmitError(page, save, '加减项金额不能为 0')
  await dialog.getByLabel('金额', { exact: true }).fill('1')
  await abortOnce(page, 'add_payroll_adjustment')
  await expectSubmitError(page, save, '网络连接失败，请重试')
  await save.click()
  await expect(dialog).toHaveCount(0)
  await expect(payTotal(page)).toHaveText(yuanFixed('1.00'))
})

test('发型师打开旧工资网址看不到任何人的工资', async ({ page }) => {
  const staff = await hire('发型师')
  await loginAs(page, staff)
  await page.goto('/payroll')
  await expect(page).toHaveURL(`/staff/${staff.id}`)
  await expect(page.getByTestId('staff-month')).toBeVisible()
  await expect(page.getByTestId('payroll-detail')).toHaveCount(0)
})

test('工资明细迟到的旧响应不覆盖当前员工', async ({ page }) => {
  const { token, staff: a, month } = await prepare()
  const { staff: b } = await prepare()
  for (const [staff, name] of [[a, '甲专属'], [b, '乙专属']] as const) await seedAdjustment(token, month, staff.id, name, '1')
  await loginOwner(page)
  const held = await holdOp(page, 'list_payroll_adjustments', { match: body => body.staff_id === a.id })
  await page.goto(`/staff/${a.id}`)
  await held.ready
  await pushRoute(page, `/staff/${b.id}`)
  const detail = page.getByTestId('payroll-detail')
  await expect(detail).toContainText('乙专属')
  await finishOp(page, 'list_payroll_adjustments', held.release, { match: body => body.staff_id === a.id, discard: true })
  await expect(detail).toContainText('乙专属')
  await expect(detail).not.toContainText('甲专属')
})

// 修改提成方案和锁月都会改变全店数据，等默认项目读取提成规则结束后运行。
test.describe('工资表全店数据 @payroll-store', () => {
  test.describe.configure({ mode: 'serial' })

  test('重复全局准备沿用已有样本', async () => {
    const before = readFileSync(payrollFixturePath, 'utf8')
    await expect(preparePayroll()).resolves.toBeUndefined()
    expect(readFileSync(payrollFixturePath, 'utf8')).toBe(before)
  })

  test('提成明细', async ({ page }) => {
    const { staff, today, version } = JSON.parse(readFileSync(payrollFixturePath, 'utf8')) as { staff: Schema['Staff'], today: string, version: Schema['CommissionSchemeVersionView'] }
    await loginOwner(page, `/staff/${staff.id}?month=${today.slice(0, 7)}`)
    await expect(part(page, 'item_commission')).toContainText('¥10.00')
    await page.getByRole('button', { name: '提成明细', exact: true }).click()
    const row = page.getByTestId('payroll-commission')
    await expect(row).toHaveCount(1)
    await expectTexts(row, '工资项目', '¥10.00', `实收（折后价） 100.00，10.00%，方案第 ${version.version} 版`)
  })

  // 此用例需要 scripts/dev.sh reset 的全新数据库，上个月必须尚未锁定。
  test('锁定上个月', async ({ page }) => {
    const { staff, month } = await prepare([['本月更正', '2']])
    const previous = previousMonth(month)
    const nextMonth = Number(month.split('-')[1]) % 12 + 1
    await seedAdjustment(await ownerToken(), previous, staff.id, '上月更正', '123')
    await loginOwner(page, '/staff')
    const brief = page.getByTestId('payroll-brief')
    // 本月还没过完：不能提前锁，只写到下个月几号自动锁定（开发库用默认的 15 号）。
    await expect(brief).toContainText(`${nextMonth}月15日自动锁定`)
    await expect(moreButton(page)).toHaveCount(0)
    await showMonth(page, previous)
    await expect(pay(page, staff.name)).toHaveText(yuanFixed('123'))
    const total = await page.getByTestId('payroll-totals').locator('td[data-col="total"]').innerText()
    const dialog = page.getByRole('dialog', { name: `提前锁定 ${label(previous)}`, exact: true })
    const lockBtn = dialog.getByRole('button', { name: '锁定', exact: true })
    const cancelBtn = dialog.getByRole('button', { name: '取消', exact: true })

    async function lockAndSwitchBack(held: { ready: Promise<void> }) {
      await lockBtn.click()
      await held.ready
      await cancelBtn.click()
      await showMonth(page, month)
      await expect(pay(page, staff.name)).toHaveText(yuanFixed('2.00'))
    }

    await lockAction(page)
    // 弹窗里的句子整数不带小数，表格里一律两位。
    await expectTexts(dialog, `全店应发 ${total.replace(/\.00$/, '')}`, '不可撤销')
    const oldError = await holdOp(page, 'lock_payroll_month', { times: 1, reply: conflict('旧锁月失败') })
    await lockAndSwitchBack(oldError)
    await finishOp(page, 'lock_payroll_month', oldError.release, { discard: true })
    expect(await page.getByText('旧锁月失败', { exact: true }).count()).toBe(0)
    await showMonth(page, previous)
    await lockAction(page)
    await rejectOnce(page, 'lock_payroll_month', '锁月暂时拒绝')
    await expectSubmitError(page, lockBtn, '锁月暂时拒绝')
    const oldSuccess = await holdOp(page, 'lock_payroll_month', { times: 1 })
    await lockAndSwitchBack(oldSuccess)
    const refreshed = page.waitForResponse(r => r.url().endsWith('/api/ops/list_payroll_months'))
    await finishOp(page, 'lock_payroll_month', oldSuccess.release)
    await (await refreshed).finished()
    await discardedResponse(page)
    // 迟到的成功只重读本月，不把本月写成已锁定，也不报成功。
    await expect(pay(page, staff.name)).toHaveText(yuanFixed('2.00'))
    await expect(brief).toContainText('自动锁定')
    expect(await page.getByText('已锁定', { exact: true }).count()).toBe(0)
    await showMonth(page, previous)
    await expect(brief).toContainText(/王老板 .+ 锁定/)
    await expect(moreButton(page)).toHaveCount(0)
    await page.goto(`/staff/${staff.id}?month=${previous}`)
    await expect(entryOf(page, '上月更正')).toBeVisible()
    await expect(page.getByTestId('payroll-detail')).toContainText('已锁定')
    await expect(page.getByTestId('payroll-detail').getByRole('button', { name: /^(删除|设置|修改|添加加减项)$/ })).toHaveCount(0)
  })
})

test('名册月份切走再切回丢弃旧工资', async ({ page }) => {
  const { token, staff, month } = await prepare([['初始', '1']])
  await loginOwner(page)
  const held = await holdOp(page, 'get_payroll', { once: true })
  await page.goto('/staff')
  await held.ready
  await showMonth(page, await secondMonth(token))
  await seedAdjustment(token, month, staff.id, '更新', '2')
  await showMonth(page, month)
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('3.00'))
  await finishOp(page, 'get_payroll', held.release, { match: body => body.month === month, discard: true })
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('3.00'))
})

test('上月底薪迟到保存刷新当前月', async ({ page }) => {
  const { token, staff, month } = await prepare([['本月', '0.10']])
  const previous = await secondMonth(token)
  await loginOwner(page, `/staff/${staff.id}?month=${previous}`)
  const dialog = await salaryEditor(page, '1234.56')
  // 先暂缓转发，让本月先读到旧底薪；释放后走真实保存，验证回包确实触发本月刷新。
  const delayed = await holdOp(page, 'set_base_salary', { times: 1, afterFetch: false })
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await delayed.ready
  await dialog.getByRole('button', { name: '关闭', exact: true }).click()
  await showMonth(page, month)
  await expect(part(page, 'base_pay')).toContainText('未设置')
  await finishOp(page, 'set_base_salary', delayed.release)
  await expect(part(page, 'base_pay')).toContainText('¥1,234.56')
  await expect(payTotal(page)).toHaveText(yuanFixed('1234.66'))
})

for (const fails of [false, true]) {
  test(`底薪旧保存${fails ? '失败' : '成功'}不影响新弹窗`, async ({ page }) => {
    const { staff } = await prepare()
    await loginOwner(page, `/staff/${staff.id}`)
    let dialog = await salaryEditor(page, '77.77')
    const delayed = await holdOp(page, 'set_base_salary', { times: 1, reply: fails ? conflict('旧底薪保存失败') : undefined })
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await delayed.ready
    await dialog.getByRole('button', { name: '关闭', exact: true }).click()
    dialog = await salaryEditor(page, '88.88')
    await finishOp(page, 'set_base_salary', delayed.release, { discard: fails })
    if (!fails) await expect(payTotal(page)).toHaveText(yuanFixed('77.77'))
    await expect(dialog).toBeVisible()
    await expect(dialog.getByLabel('金额', { exact: true })).toHaveValue('88.88')
    await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
    expect(await page.getByText(fails ? '旧底薪保存失败' : '底薪已保存', { exact: true }).count()).toBe(0)
  })
}

test('工资加载断网后可以换月，换回来重新读', async ({ page }) => {
  const { token, staff, month } = await prepare([['加载', '0.20']])
  const previous = await secondMonth(token)
  await loginOwner(page)
  await abortOnce(page, 'get_payroll')
  await page.goto('/staff')
  await expectTexts(page.getByTestId('load-error'), '员工加载失败', '网络连接失败，请重试')
  await showMonth(page, previous)
  await expect(page.getByTestId('staff-list')).toBeVisible()
  await showMonth(page, month)
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('0.20'))
})

test('工资旧请求结束不能冒充新月份', async ({ page }) => {
  const { token, month } = await prepare()
  const previous = await secondMonth(token)
  await loginOwner(page)
  const first = { ready: deferred(), gate: deferred() }
  const second = { ready: deferred(), gate: deferred() }
  await page.route('**/api/ops/get_payroll', async (route) => {
    const slot = route.request().postDataJSON().month === month ? first : second
    slot.ready.resolve()
    await slot.gate.promise
    await route.fulfill({ response: await route.fetch() })
  })
  await page.goto('/staff')
  await first.ready.promise
  await showMonth(page, previous)
  await second.ready.promise
  await finishOp(page, 'get_payroll', first.gate.resolve, { match: body => body.month === month, discard: true })
  await expect(page.getByTestId('staff-list')).toHaveCount(0)
  await finishOp(page, 'get_payroll', second.gate.resolve, { match: body => body.month === previous })
  await expect(page.getByTestId('staff-list')).toBeVisible()
  await expect(page.getByTestId('payroll-brief')).toContainText(new RegExp(`^${Number(previous.slice(5))}月(工资|项目业绩)`)) // 上月还没设工资时写业绩
})

test('删除加减项拒绝和断网后可重试且空备注没有前导分隔符', async ({ page }) => {
  const { staff } = await prepare([['无备注', '0.30']])
  await loginOwner(page, `/staff/${staff.id}`)
  const entry = entryOf(page, '无备注')
  await expect(entry.getByTestId('adjustment-meta')).toHaveText(/^王老板，/)
  await entry.getByRole('button', { name: '删除', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '删除加减项「无备注」？', exact: true })
  const button = dialog.getByRole('button', { name: '删除', exact: true })
  await rejectOnce(page, 'delete_payroll_adjustment', '删除暂时拒绝')
  await expectSubmitError(page, button, '删除暂时拒绝')
  await abortOnce(page, 'delete_payroll_adjustment')
  await expectSubmitError(page, button, '网络连接失败，请重试')
  await button.click()
  await expect(dialog).toHaveCount(0)
  await expect(entry).toHaveCount(0)
})

for (const fails of [false, true]) {
  test(`加减项旧删除${fails ? '失败' : '成功'}不影响新确认窗口`, async ({ page }) => {
    const { staff } = await prepare([['删除甲', '1'], ['删除乙', '1']])
    await loginOwner(page, `/staff/${staff.id}`)
    await entryOf(page, '删除甲').getByRole('button', { name: '删除', exact: true }).click()
    const a = page.getByRole('dialog', { name: '删除加减项「删除甲」？', exact: true })
    const delayed = await holdOp(page, 'delete_payroll_adjustment', { times: 1, reply: fails ? conflict('旧删除失败') : undefined })
    await a.getByRole('button', { name: '删除', exact: true }).click()
    await delayed.ready
    await a.getByRole('button', { name: '取消', exact: true }).click()
    await entryOf(page, '删除乙').getByRole('button', { name: '删除', exact: true }).click()
    const b = page.getByRole('dialog', { name: '删除加减项「删除乙」？', exact: true })
    await finishOp(page, 'delete_payroll_adjustment', delayed.release, { discard: fails })
    if (!fails) await expect(entryOf(page, '删除甲')).toHaveCount(0)
    await expect(b).toBeVisible()
    await expect(b.getByRole('button', { name: '删除', exact: true })).toBeEnabled()
    expect(await page.getByText(fails ? '旧删除失败' : '已删除', { exact: true }).count()).toBe(0)
  })
}

test('加减项关掉窗口后才存好，明细照样刷新', async ({ page }) => {
  const { staff } = await prepare([['原有', '1']])
  await loginOwner(page, `/staff/${staff.id}`)
  const dialog = await adjustmentEditor(page, '迟到加项', '0.10')
  const delayed = await holdOp(page, 'add_payroll_adjustment', { times: 1, afterFetch: false })
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await delayed.ready
  await dialog.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(entryOf(page, '原有')).toBeVisible()
  await expect(entryOf(page, '迟到加项')).toHaveCount(0)
  await finishOp(page, 'add_payroll_adjustment', delayed.release)
  await expect(entryOf(page, '迟到加项')).toContainText('+¥0.10')
  await expect(payTotal(page)).toHaveText(yuanFixed('1.10'))
})

test('月份列表迟到错误不提示到其他页面', async ({ page }) => {
  await loginOwner(page)
  const delayed = await holdOp(page, 'list_payroll_months', { times: 1, reply: conflict('旧月份列表失败') })
  await page.goto('/staff')
  await delayed.ready
  await openNav(page, '顾客')
  await expect(page).toHaveURL('/customers')
  await finishOp(page, 'list_payroll_months', delayed.release, { discard: true })
  expect(await page.getByText('旧月份列表失败', { exact: true }).count()).toBe(0)
})

// 用固定的可锁月份，所有工资读写都在浏览器里拦下，不改全店的底薪或锁月状态。
// 名册重读的由头用「新建员工」存好（也拦下）：别处改了工资后，名册就是这样重读的。
async function lockScenario(page: Page, hasOpenBackfill = false) {
  await loginOwner(page)
  const staff = { id: 'synthetic-staff', name: '小林' }
  const period = { month: '2026-11', locked: false, auto_lock_date: '2026-12-15', locked_at: null, locked_by: null, auto_locked: false }
  const older = { ...period, month: '2026-10', auto_lock_date: '2026-11-15' }
  const totals = {
    applied_amount: '3000.00', base_pay: '3000.00', item_commission: '0.00', consume_commission: '0.00',
    labor_commission: '0.00', sale_commission: '0.00', commission_total: '0.00', guarantee_top_up: '0.00',
    adjustments_total: '0.00', total: '3000.00'
  }
  const locks: string[] = []
  const stub = (op: string, json: object) => page.route(`**/api/ops/${op}`, r => r.fulfill({ json }))
  await stub('list_payroll_months', { entries: [{ ...period, lockable: !hasOpenBackfill, has_open_backfill: hasOpenBackfill }, { ...older, lockable: false }] })
  await stub('create_staff', { id: 'new-staff', name: '新员工' })
  await page.route('**/api/ops/get_payroll', (r) => {
    const isOlder = r.request().postDataJSON().month === older.month
    const amounts = isOlder ? { ...totals, applied_amount: '4000.00', base_pay: '4000.00', adjustments_total: '0.00', total: '4000.00' } : totals
    return r.fulfill({ json: { ...(isOlder ? older : period), totals: amounts, lines: [{ ...amounts, staff, active: true, mode: 'base' }] } })
  })
  await page.route('**/api/ops/lock_payroll_month', (r) => {
    locks.push(r.request().postDataJSON().month)
    return r.fulfill({ status: 409, json: { detail: '测试拦截锁定' } })
  })
  await page.goto('/staff?month=2026-11')
  await expect(pay(page, staff.name)).toHaveText('¥3,000.00')
  // 上个月的工资也读完了，后面扣住的就只会是这个月的。
  await expect(page.getByTestId('payroll-brief')).toContainText('较 10月减少 ¥1,000')
  const dialog = page.getByRole('dialog', { name: '提前锁定 2026年11月', exact: true })
  return { staff, totals, locks, dialog, lock: dialog.getByRole('button', { name: '锁定', exact: true }) }
}

function addBonus(totals: { adjustments_total: string, total: string }) {
  totals.adjustments_total = '200.00'
  totals.total = '3200.00'
}

async function rereadRoster(page: Page) {
  await page.getByRole('button', { name: '新建员工', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '新建员工', exact: true })
  await dialog.getByLabel('姓名', { exact: true }).fill('新员工')
  await dialog.getByLabel('编号', { exact: true }).fill('新编号')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function triggerLockRecheck(page: Page, dialog: Locator, lock: Locator, mutate: () => void) {
  await lockAction(page)
  await expect(dialog).toContainText('全店应发 ¥3,000')
  mutate()
  await lock.click()
  await expect(dialog).toHaveCount(0)
}

test('工资锁定核对：有未结补录单时说明原因，不能提前锁定', async ({ page }) => {
  const { locks } = await lockScenario(page, true)
  const brief = page.getByTestId('payroll-brief')
  await expect(brief).toContainText('补录单未结账，结清后才能锁定工资')
  await expect(brief).not.toContainText('自动锁定')
  await expect(moreButton(page)).toHaveCount(0)
  expect(locks).toEqual([])
})

test('工资锁定核对：工资重读未返回时不能确认旧金额', async ({ page }) => {
  const { staff, totals, dialog, locks } = await lockScenario(page)
  const delayed = await holdFallback(page, 'get_payroll')
  addBonus(totals)
  await rereadRoster(page)
  await delayed.ready
  try {
    await expect(moreButton(page)).toHaveCount(0)
  } finally {
    await finishOp(page, 'get_payroll', delayed.release)
  }
  await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  await lockAction(page)
  await expect(dialog).toContainText('全店应发 ¥3,200')
  expect(locks).toEqual([])
})

test('工资锁定核对：确认前金额变动先回到新表，重新确认才提交锁定', async ({ page }) => {
  const { staff, totals, locks, dialog, lock } = await lockScenario(page)
  await triggerLockRecheck(page, dialog, lock, () => addBonus(totals))
  await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  await expect(page.getByText('工资表已变化，请重新核对后再锁定', { exact: true })).toBeVisible()
  expect(locks).toEqual([])
  await lockAction(page)
  await expect(dialog).toContainText('全店应发 ¥3,200')
  await lock.click()
  await expect(page.getByText('测试拦截锁定', { exact: true })).toBeVisible()
  expect(locks).toEqual(['2026-11'])
})

test('工资锁定核对：合计不变但明细有改动也要重新确认', async ({ page }) => {
  const { totals, locks, dialog, lock } = await lockScenario(page)
  await triggerLockRecheck(page, dialog, lock, () => {
    totals.applied_amount = totals.base_pay = '2800.00'
    totals.adjustments_total = '200.00'
  })
  await expect(page.getByText('工资表已变化，请重新核对后再锁定', { exact: true })).toBeVisible()
  expect(locks).toEqual([])
})

test('工资锁定核对：核对中取消并换月，旧响应不锁月也不覆盖新表', async ({ page }) => {
  const { staff, locks, dialog, lock } = await lockScenario(page)
  await lockAction(page)
  const delayed = await holdFallback(page, 'get_payroll')
  await lock.click()
  await delayed.ready
  await expect(lock).toBeDisabled()
  await dialog.getByRole('button', { name: '取消', exact: true }).click()
  await showMonth(page, '2026-10')
  await expect(pay(page, staff.name)).toHaveText('¥4,000.00')
  await finishOp(page, 'get_payroll', delayed.release, { discard: true })
  await expect(pay(page, staff.name)).toHaveText('¥4,000.00')
  await expect(dialog).toHaveCount(0)
  expect(locks).toEqual([])
})

test('工资锁定核对：重读失败或锁定前复读断网，都不能沿用旧工资', async ({ page }) => {
  const { staff, totals, locks, lock } = await lockScenario(page)
  for (const step of ['重读', '确认']) {
    if (step === '重读') {
      addBonus(totals)
      await abortOnce(page, 'get_payroll')
      await rereadRoster(page)
    } else {
      await lockAction(page)
      await abortOnce(page, 'get_payroll')
      await lock.click()
    }
    const retry = page.getByTestId('load-error')
    await expect(retry).toContainText('员工加载失败')
    await expect(moreButton(page)).toHaveCount(0)
    expect(locks).toEqual([])
    await retry.getByRole('button', { name: '重试', exact: true }).click()
    await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
    await expect(page.getByTestId('payroll-brief')).toContainText('较 10月减少 ¥800')
  }
})
