import { readFileSync } from 'node:fs'
import { expect, test, type Locator, type Page } from '@playwright/test'
import type { components } from '../app/utils/api'
import { yuanFixed } from '../app/utils/money'
import { createStaff, getBusinessDate, ownerToken } from './fixtures/seed'
import { abortOnce, choose, deferred, expectTexts, holdOp, loginOwner, loginRole, previousMonth } from './fixtures/ui'
import { api, menuAction, navLabels, openNav, showMonth, shownMonth, uniqueSuffix } from './helpers'
import preparePayroll from './payroll.setup'

type Schema = components['schemas']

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

async function selectMonth(page: Page, month: string, locked = false) {
  await showMonth(page, month)
  await expect(shownMonth(page)).toHaveText(`${label(month)}${locked ? '（已锁定）' : ''}`)
}

// 设置底薪、添加加减项、提前锁定收在标题右边的「更多」里。
function payrollAction(page: Page, name: string) {
  return menuAction(page, page.getByRole('main').getByRole('button', { name: '更多', exact: true }), name)
}

function row(page: Page, name: string) {
  return page.locator('[data-testid="payroll-table"] tbody tr').filter({ has: page.getByRole('button', { name, exact: true, includeHidden: true }) })
}

function cell(page: Page, name: string, col: string) {
  return row(page, name).locator(`td[data-col="${col}"]`)
}

// 实发那一格。
function pay(page: Page, name: string) {
  return cell(page, name, 'total')
}

async function expectCols(page: Page, name: string, cols: Record<string, string>) {
  for (const [col, text] of Object.entries(cols)) await expect(cell(page, name, col)).toHaveText(text)
}

async function adjustmentEditor(page: Page, staff: string, name: string, amount: string, note?: string) {
  await payrollAction(page, '添加加减项')
  const dialog = page.getByRole('dialog', { name: '添加加减项', exact: true })
  await choose(page, dialog, '员工', staff)
  await dialog.getByLabel('名称', { exact: true }).fill(name)
  await dialog.getByLabel('金额', { exact: true }).fill(amount)
  if (note !== undefined) await dialog.getByLabel('备注', { exact: true }).fill(note)
  return dialog
}

async function adjustment(page: Page, staff: string, name: string, amount: string) {
  const dialog = await adjustmentEditor(page, staff, name, amount, '工资测试备注')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function salaryEditor(page: Page, staffName: string, amount = '77.77') {
  await payrollAction(page, '设置底薪')
  const dialog = page.getByRole('dialog', { name: '设置底薪', exact: true })
  await choose(page, dialog, '员工', staffName)
  await dialog.getByLabel('金额', { exact: true }).fill(amount)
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

// 合计行的实发等于各行实发之和。金额写成 ¥1,234.50、−¥50.00，零写「—」。
async function assertTotal(page: Page) {
  const table = page.getByTestId('payroll-table')
  const values = await table.locator('tbody td[data-col="total"]').allInnerTexts()
  const total = await table.locator('tfoot td[data-col="total"]').innerText()
  const cents = (v: string) => {
    const t = v.trim()
    return t === '—' ? 0 : (/^[−-]/.test(t) ? -1 : 1) * Math.round(Number(t.replace(/[−\-¥,]/g, '')) * 100)
  }
  expect(cents(total)).toBe(values.reduce((sum, value) => sum + cents(value), 0))
}

test('老板设置底薪和加减项', async ({ page }) => {
  const { staff, month } = await prepare()
  await loginOwner(page, '/payroll')
  await payrollAction(page, '设置底薪')
  const dialog = page.getByRole('dialog', { name: '设置底薪', exact: true })
  await choose(page, dialog, '员工', staff.name)
  await expectTexts(dialog, '当前：未设置', `从 ${label(month)} 起执行`)
  await dialog.getByRole('radio', { name: '保底', exact: true }).click()
  await dialog.getByLabel('金额', { exact: true }).fill('3000')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await adjustment(page, staff.name, '奖励', '200')
  await adjustment(page, staff.name, '更正', '-50')
  await expectCols(page, staff.name, { base_pay: '保底 ¥3,000.00', item_commission: '—', guarantee_top_up: '¥3,000.00', adjustments_total: '¥150.00', total: '¥3,150.00' })
  await assertTotal(page)
  await row(page, staff.name).click()
  const entry = page.getByTestId('payroll-adjustment').filter({ hasText: '更正' })
  await expect(entry).toContainText('−¥50.00')
  await entry.getByRole('button', { name: '删除', exact: true }).click()
  const confirmation = page.getByRole('dialog', { name: '删除加减项「更正」？', exact: true })
  await expect(confirmation).toBeVisible()
  await confirmation.getByRole('button', { name: '删除', exact: true }).click()
  await expect(entry).toHaveCount(0)
  await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  await assertTotal(page)
})

test('工资表保存断网和拒绝后可以重试', async ({ page }) => {
  const { staff } = await prepare()
  await loginOwner(page, '/payroll')
  const dialog = await adjustmentEditor(page, staff.name, '重试', '0')
  const save = dialog.getByRole('button', { name: '保存', exact: true })
  await expectSubmitError(page, save, '加减项金额不能为 0')
  await dialog.getByLabel('金额', { exact: true }).fill('1')
  await abortOnce(page, 'add_payroll_adjustment')
  await expectSubmitError(page, save, '网络连接失败，请重试')
  await save.click()
  await expect(dialog).toHaveCount(0)
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('1.00'))
})

test('发型师没有工资表权限', async ({ page }) => {
  await loginRole(page, '发型师')
  expect(await navLabels(page)).not.toContain('工资表')
  await page.goto('/payroll')
  await expect(page).toHaveURL('/forbidden')
})

test('工资明细迟到的旧响应不覆盖当前员工', async ({ page }) => {
  const { token, staff: a, month } = await prepare()
  const { staff: b } = await prepare()
  for (const [staff, name] of [[a, '甲专属'], [b, '乙专属']] as const) await seedAdjustment(token, month, staff.id, name, '1')
  await loginOwner(page, '/payroll')
  const held = await holdOp(page, 'list_payroll_adjustments', { match: body => body.staff_id === a.id })
  await row(page, a.name).click()
  await held.ready
  await row(page, b.name).click()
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
    await loginOwner(page, '/payroll')
    await expect(cell(page, staff.name, 'item_commission')).toHaveText('¥10.00')
    await row(page, staff.name).click()
    await expect(page.getByTestId('payroll-commission')).toContainText(`${today}，项目业绩，¥10.00`)
    await expect(page.getByTestId('payroll-commission')).toContainText(`实收（折后价） 100.00，10.00%，方案第 ${version.version} 版`)
    await expect(page.getByTestId('commission-totals')).toContainText('项目业绩 ¥10.00')
  })

  // 此用例需要 scripts/dev.sh reset 的全新数据库，上个月必须尚未锁定。
  test('锁定上个月', async ({ page }) => {
    const { staff, month } = await prepare([['本月更正', '2']])
    const previous = previousMonth(month)
    const nextMonth = Number(month.split('-')[1]) % 12 + 1
    await loginOwner(page, '/payroll')
    // 本月还没过完：不能提前锁，只写到下个月几号自动锁定（开发库用默认的 15 号）。
    await expect(page.getByText(`${nextMonth} 月 15 日自动锁定，锁定后不可修改`, { exact: true })).toBeVisible()
    await page.getByRole('main').getByRole('button', { name: '更多', exact: true }).click()
    await expect(page.getByRole('menuitem', { name: '设置底薪' })).toBeVisible()
    await expect(page.getByRole('menuitem', { name: '提前锁定' })).toHaveCount(0)
    await page.keyboard.press('Escape')
    await selectMonth(page, previous)
    await adjustment(page, staff.name, '上月更正', '123')
    await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'false')
    const total = await page.getByTestId('payroll-totals').locator('td[data-col="total"]').innerText()
    const dialog = page.getByRole('dialog', { name: `提前锁定 ${label(previous)}`, exact: true })
    const lockBtn = dialog.getByRole('button', { name: '锁定', exact: true })
    const cancelBtn = dialog.getByRole('button', { name: '取消', exact: true })

    async function lockAndSwitchBack(held: { ready: Promise<void> }) {
      await lockBtn.click()
      await held.ready
      await cancelBtn.click()
      await selectMonth(page, month)
      await expect(pay(page, staff.name)).toHaveText(yuanFixed('2.00'))
    }

    await payrollAction(page, '提前锁定')
    // 弹窗里的句子整数不带小数，表格里一律两位。
    await expectTexts(dialog, `全店应发 ${total.replace(/\.00$/, '')}`, '不可撤销')
    await cancelBtn.click()
    await expect(page.getByText('未锁定', { exact: true })).toBeVisible()
    await payrollAction(page, '提前锁定')
    const oldError = await holdOp(page, 'lock_payroll_month', { times: 1, reply: conflict('旧锁月失败') })
    await lockAndSwitchBack(oldError)
    await finishOp(page, 'lock_payroll_month', oldError.release, { discard: true })
    expect(await page.getByText('旧锁月失败', { exact: true }).count()).toBe(0)
    await selectMonth(page, previous)
    await payrollAction(page, '提前锁定')
    await rejectOnce(page, 'lock_payroll_month', '锁月暂时拒绝')
    await expectSubmitError(page, lockBtn, '锁月暂时拒绝')
    const oldSuccess = await holdOp(page, 'lock_payroll_month', { times: 1 })
    await lockAndSwitchBack(oldSuccess)
    const salary = await salaryEditor(page, staff.name, '88')
    const refreshed = page.waitForResponse(r => r.url().endsWith('/api/ops/list_payroll_months'))
    await finishOp(page, 'lock_payroll_month', oldSuccess.release)
    await (await refreshed).finished()
    await discardedResponse(page)
    await expect(salary).toBeVisible()
    await expect(page.getByText('未锁定', { exact: true })).toBeVisible()
    await expect(pay(page, staff.name)).toHaveText(yuanFixed('2.00'))
    expect(await page.getByText('已锁定', { exact: true }).count()).toBe(0)
    await salary.getByRole('button', { name: '关闭', exact: true }).click()
    await selectMonth(page, previous, true)
    await expect(page.getByText('已锁定', { exact: true })).toBeVisible()
    await expect(page.getByText(/^王老板 .+ 锁定$/)).toBeVisible()
    await expect(page.getByRole('main').getByRole('button', { name: '更多', exact: true })).toHaveCount(0)
    await row(page, staff.name).click()
    await expect(page.getByTestId('payroll-adjustment')).toContainText('上月更正')
    await expect(page.getByTestId('payroll-detail').getByRole('button', { name: '删除', exact: true })).toHaveCount(0)
  })
})

test('工资表月份切走再切回丢弃旧工资表', async ({ page }) => {
  const { token, staff, month } = await prepare([['初始', '1']])
  await loginOwner(page)
  const held = await holdOp(page, 'get_payroll', { once: true })
  await page.goto('/payroll')
  await held.ready
  await selectMonth(page, await secondMonth(token))
  await seedAdjustment(token, month, staff.id, '更新', '2')
  await selectMonth(page, month)
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('3.00'))
  await finishOp(page, 'get_payroll', held.release, { match: body => body.month === month, discard: true })
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('3.00'))
})

test('上月底薪迟到保存刷新当前月', async ({ page }) => {
  const { token, staff, month } = await prepare([['本月', '0.10']])
  const previous = await secondMonth(token)
  await loginOwner(page, '/payroll')
  await selectMonth(page, previous)
  const dialog = await salaryEditor(page, staff.name, '1234.56')
  // 先暂缓转发，让本月先读到旧底薪；释放后走真实保存，验证回包确实触发本月刷新。
  const delayed = await holdOp(page, 'set_base_salary', { times: 1, afterFetch: false })
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await delayed.ready
  await dialog.getByRole('button', { name: '关闭', exact: true }).click()
  await selectMonth(page, month)
  await expect(cell(page, staff.name, 'base_pay')).toHaveText('—')
  await finishOp(page, 'set_base_salary', delayed.release)
  await expectCols(page, staff.name, { base_pay: '¥1,234.56', total: yuanFixed('1234.66') })
  await assertTotal(page)
})

for (const fails of [false, true]) {
  test(`底薪旧保存${fails ? '失败' : '成功'}不影响新弹窗`, async ({ page }) => {
    const { staff: a } = await prepare()
    const { staff: b } = await prepare()
    await loginOwner(page, '/payroll')
    let dialog = await salaryEditor(page, a.name)
    const delayed = await holdOp(page, 'set_base_salary', { times: 1, reply: fails ? conflict('旧底薪保存失败') : undefined })
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await delayed.ready
    await dialog.getByRole('button', { name: '关闭', exact: true }).click()
    dialog = await salaryEditor(page, b.name, '88.88')
    const refreshed = fails ? undefined : page.waitForResponse(r => r.url().endsWith('/api/ops/get_payroll'))
    await finishOp(page, 'set_base_salary', delayed.release, { discard: fails })
    if (!fails) {
      await (await refreshed!).finished()
      await expect(pay(page, a.name)).toHaveText(yuanFixed('77.77'))
    }
    await expect(dialog).toBeVisible()
    await expect(dialog.getByLabel('金额', { exact: true })).toHaveValue('88.88')
    await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
    expect(await page.getByText(fails ? '旧底薪保存失败' : '底薪已保存', { exact: true }).count()).toBe(0)
  })
}

test('工资加载断网后结束加载并可换月重试', async ({ page }) => {
  const { token, staff, month } = await prepare([['加载', '0.20']])
  const previous = await secondMonth(token)
  await loginOwner(page)
  await abortOnce(page, 'get_payroll')
  await page.goto('/payroll')
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'false')
  await selectMonth(page, previous)
  await selectMonth(page, month)
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('0.20'))
  await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'false')
})

test('工资旧请求结束不能清除新月份加载状态', async ({ page }) => {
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
  await page.goto('/payroll')
  await first.ready.promise
  await selectMonth(page, previous)
  await second.ready.promise
  await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'true')
  await finishOp(page, 'get_payroll', first.gate.resolve, { match: body => body.month === month, discard: true })
  await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'true')
  await finishOp(page, 'get_payroll', second.gate.resolve, { match: body => body.month === previous })
  await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'false')
})

test('删除加减项拒绝和断网后可重试且空备注没有前导分隔符', async ({ page }) => {
  const { staff } = await prepare([['无备注', '0.30']])
  await loginOwner(page, '/payroll')
  await row(page, staff.name).click()
  const entry = page.getByTestId('payroll-adjustment').filter({ hasText: '无备注' })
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
    await loginOwner(page, '/payroll')
    await row(page, staff.name).click()
    const entry = (name: string) => page.getByTestId('payroll-adjustment').filter({ hasText: name })
    await entry('删除甲').getByRole('button', { name: '删除', exact: true }).click()
    const a = page.getByRole('dialog', { name: '删除加减项「删除甲」？', exact: true })
    const delayed = await holdOp(page, 'delete_payroll_adjustment', { times: 1, reply: fails ? conflict('旧删除失败') : undefined })
    await a.getByRole('button', { name: '删除', exact: true }).click()
    await delayed.ready
    await a.getByRole('button', { name: '取消', exact: true }).click()
    await entry('删除乙').getByRole('button', { name: '删除', exact: true }).click()
    const b = page.getByRole('dialog', { name: '删除加减项「删除乙」？', exact: true })
    await finishOp(page, 'delete_payroll_adjustment', delayed.release, { discard: fails })
    if (!fails) await expect(entry('删除甲')).toHaveCount(0)
    await expect(b).toBeVisible()
    await expect(b.getByRole('button', { name: '删除', exact: true })).toBeEnabled()
    expect(await page.getByText(fails ? '旧删除失败' : '已删除', { exact: true }).count()).toBe(0)
  })
}

test('加减项迟到保存刷新匹配的当前明细', async ({ page }) => {
  const { staff } = await prepare([['原有', '1']])
  await loginOwner(page, '/payroll')
  const dialog = await adjustmentEditor(page, staff.name, '迟到加项', '0.10')
  const delayed = await holdOp(page, 'add_payroll_adjustment', { times: 1, afterFetch: false })
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await delayed.ready
  await dialog.getByRole('button', { name: '关闭', exact: true }).click()
  await row(page, staff.name).click()
  const detail = page.getByTestId('payroll-detail')
  await expect(detail).toContainText('原有')
  await expect(detail).not.toContainText('迟到加项')
  await finishOp(page, 'add_payroll_adjustment', delayed.release)
  await expect(detail).toContainText('迟到加项 +¥0.10')
  await expect(pay(page, staff.name)).toHaveText(yuanFixed('1.10'))
})

test('月份列表迟到错误不提示到其他页面', async ({ page }) => {
  await loginOwner(page)
  const delayed = await holdOp(page, 'list_payroll_months', { times: 1, reply: conflict('旧月份列表失败') })
  await page.goto('/payroll')
  await delayed.ready
  await openNav(page, '考勤')
  await expect(page).toHaveURL('/attendance')
  await expect(page.getByRole('heading', { level: 1, name: '考勤', exact: true })).toBeVisible()
  await finishOp(page, 'list_payroll_months', delayed.release, { discard: true })
  expect(await page.getByText('旧月份列表失败', { exact: true }).count()).toBe(0)
})

// 用固定的可锁月份，所有工资读写都在浏览器里拦下，不改全店的底薪或锁月状态。
async function lockScenario(page: Page, hasOpenBackfill = false) {
  await loginOwner(page)
  const staff = { id: 'synthetic-staff', name: '小林' }
  const period = { month: '2026-11', locked: false, auto_lock_date: '2026-12-15', locked_at: null, locked_by: null, auto_locked: false }
  // 后端从新到旧列月份，默认看第一个。
  const older = { ...period, month: '2026-10', auto_lock_date: '2026-11-15' }
  const totals = {
    applied_amount: '3000.00', base_pay: '3000.00', item_commission: '0.00', consume_commission: '0.00',
    labor_commission: '0.00', sale_commission: '0.00', commission_total: '0.00', guarantee_top_up: '0.00',
    adjustments_total: '0.00', total: '3000.00'
  }
  const locks: string[] = []
  const stub = (op: string, json: object) => page.route(`**/api/ops/${op}`, r => r.fulfill({ json }))
  await stub('list_payroll_months', { entries: [{ ...period, lockable: !hasOpenBackfill, has_open_backfill: hasOpenBackfill }, { ...older, lockable: false }] })
  await stub('list_base_salaries', { entries: [{ staff, active: true, base_salary: null }] })
  await stub('list_attendance_summary', { entries: [] })
  await page.route('**/api/ops/get_payroll', (r) => {
    const isOlder = r.request().postDataJSON().month === older.month
    const amounts = isOlder ? { ...totals, applied_amount: '4000.00', base_pay: '4000.00', total: '4000.00' } : totals
    return r.fulfill({ json: { ...(isOlder ? older : period), totals: amounts, lines: [{ ...amounts, staff, active: true, mode: 'base' }] } })
  })
  await page.route('**/api/ops/add_payroll_adjustment', async (r) => {
    expect(r.request().postDataJSON()).toMatchObject({ month: period.month, staff_id: staff.id, amount: '200' })
    totals.adjustments_total = '200.00'
    totals.total = '3200.00'
    await r.fulfill({ json: {} })
  })
  await page.route('**/api/ops/lock_payroll_month', (r) => {
    locks.push(r.request().postDataJSON().month)
    return r.fulfill({ status: 409, json: { detail: '测试拦截锁定' } })
  })
  await page.goto('/payroll')
  await expect(pay(page, staff.name)).toHaveText('¥3,000.00')
  const dialog = page.getByRole('dialog', { name: '提前锁定 2026年11月', exact: true })
  return { staff, totals, locks, dialog, lock: dialog.getByRole('button', { name: '锁定', exact: true }) }
}

async function triggerLockRecheck(page: Page, dialog: Locator, lock: Locator, mutate: () => void) {
  await payrollAction(page, '提前锁定')
  await expect(dialog).toContainText('全店应发 ¥3,000')
  mutate()
  await lock.click()
  await expect(dialog).toHaveCount(0)
}

test('工资锁定核对：有未结补录单时说明原因，不能提前锁定', async ({ page }) => {
  const { locks } = await lockScenario(page, true)
  await expect(page.getByText('本月还有补录单未结账，结清后才能锁定工资。', { exact: true })).toBeVisible()
  await expect(page.getByText('自动锁定，锁定后不可修改')).toHaveCount(0)
  await page.getByRole('main').getByRole('button', { name: '更多', exact: true }).click()
  await expect(page.getByRole('menuitem', { name: '设置底薪', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '提前锁定', exact: true })).toHaveCount(0)
  expect(locks).toEqual([])
})

test('工资锁定核对：加项后的工资表未返回时不能确认旧金额', async ({ page }) => {
  const { staff, dialog, locks } = await lockScenario(page)
  const delayed = await holdFallback(page, 'get_payroll')
  await adjustment(page, staff.name, '奖励', '200')
  await delayed.ready
  await expect(page.getByTestId('payroll-table')).toHaveAttribute('aria-busy', 'true')
  await page.getByRole('main').getByRole('button', { name: '更多', exact: true }).click()
  const action = page.getByRole('menuitem', { name: '提前锁定', exact: true })
  try {
    await expect(action).toBeDisabled()
  } finally {
    await finishOp(page, 'get_payroll', delayed.release)
  }
  await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  await action.click()
  await expect(dialog).toContainText('全店应发 ¥3,200')
  expect(locks).toEqual([])
})

test('工资锁定核对：确认前金额变动先回到新表，重新确认才提交锁定', async ({ page }) => {
  const { staff, totals, locks, dialog, lock } = await lockScenario(page)
  await triggerLockRecheck(page, dialog, lock, () => {
    totals.adjustments_total = '200.00'
    totals.total = '3200.00'
  })
  await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  await expect(page.getByText('工资表已变化，请重新核对后再锁定', { exact: true })).toBeVisible()
  expect(locks).toEqual([])
  await payrollAction(page, '提前锁定')
  await expect(dialog).toContainText('全店应发 ¥3,200')
  await lock.click()
  await expect(page.getByText('测试拦截锁定', { exact: true })).toBeVisible()
  expect(locks).toEqual(['2026-11'])
})

test('工资锁定核对：合计不变但明细有改动也要重新确认', async ({ page }) => {
  const { staff, totals, locks, dialog, lock } = await lockScenario(page)
  await triggerLockRecheck(page, dialog, lock, () => {
    totals.applied_amount = totals.base_pay = '2800.00'
    totals.adjustments_total = '200.00'
  })
  await expectCols(page, staff.name, { base_pay: '¥2,800.00', total: '¥3,000.00' })
  expect(locks).toEqual([])
})

test('工资锁定核对：核对中取消并换月，旧响应不锁月也不覆盖新表', async ({ page }) => {
  const { staff, locks, dialog, lock } = await lockScenario(page)
  await payrollAction(page, '提前锁定')
  const delayed = await holdFallback(page, 'get_payroll')
  await lock.click()
  await delayed.ready
  await expect(lock).toBeDisabled()
  await dialog.getByRole('button', { name: '取消', exact: true }).click()
  await selectMonth(page, '2026-10')
  await expect(pay(page, staff.name)).toHaveText('¥4,000.00')
  await finishOp(page, 'get_payroll', delayed.release, { discard: true })
  await expect(pay(page, staff.name)).toHaveText('¥4,000.00')
  await expect(dialog).toHaveCount(0)
  expect(locks).toEqual([])
})

test('工资锁定核对：加项后刷新失败或锁定前复读断网，都不能沿用旧工资', async ({ page }) => {
  const { staff, locks, lock } = await lockScenario(page)
  for (const step of ['调整', '确认']) {
    await abortOnce(page, 'get_payroll')
    if (step === '调整') await adjustment(page, staff.name, '奖励', '200')
    else {
      await payrollAction(page, '提前锁定')
      await lock.click()
    }
    const retry = page.getByTestId('load-error')
    await expect(retry).toContainText('工资表加载失败')
    await expect(page.getByRole('main').getByRole('button', { name: '更多', exact: true })).toHaveCount(0)
    expect(locks).toEqual([])
    await retry.getByRole('button', { name: '重试', exact: true }).click()
    await expect(pay(page, staff.name)).toHaveText('¥3,200.00')
  }
})
