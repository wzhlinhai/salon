import { expect, test, type Page } from '@playwright/test'
import { checkoutOrder, getBusinessDate, openOrder, ownerToken, seedShop } from './fixtures/seed'
import { expectTexts, loginOwner } from './fixtures/ui'
import { api, cash, hire, login } from './helpers'
import { addDays, weekdayOf } from '../app/utils/datetime'
import { yuan } from '../app/utils/money'
import { shortDate } from '../app/utils/customer'

// 收银页看过去的一天：对账、日结、封账（旧网址 /closing 转过来）：日结昨天、重新日结出第 2 版；封账到一个月前那天，只有下一天能接着封，店长看不到撤销，老板写原因撤销。
// 封账会挡住之后对那天以前的改动，所以排在改单的项目都跑完之后（playwright.config 的 closing 项目），用完就撤销；工资表锁上个月排在它之后。
// 要求库里还没封过账：单独跑也要先 scripts/dev.sh reset。
test.describe.configure({ mode: 'serial' })

type Line = { method: string, label: string, amount: string }

// 页头日期写法：11月24日 周一。
function dayLabel(day: string) {
  return `${Number(day.slice(5, 7))}月${Number(day.slice(8))}日 ${weekdayOf(day)}`
}

async function setup() {
  const token = await ownerToken()
  return { token, today: await getBusinessDate(token) }
}

// 昨天补录一单现金结账，让昨天成为要日结的营业日。
async function businessYesterday(today: string) {
  const { token, staff, item, customer } = await seedShop('日结', { price: '128.00', required: false, withPhone: false })
  const order = await openOrder(token, { customerId: customer.id, itemId: item.id, staffId: staff.id, paper_date: addDays(today, -1) })
  await checkoutOrder(token, order.id, cash('128.00'))
}

function plus(amount: string, delta: number) {
  return (Number(amount) + delta).toFixed(2)
}

async function confirmClose(page: Page) {
  await page.getByRole('button', { name: '确认日结', exact: true }).click()
}

test('日结昨天，重新日结后留下两版记录 @closing', async ({ page }) => {
  const { token, today } = await setup()
  const yesterday = addDays(today, -1)
  await businessYesterday(today)
  const preview = await api<{ on_site: Line[] }>(token, 'preview_day_close', { date: yesterday })
  const cashLine = preview.on_site.find(l => l.method === 'cash')!

  await loginOwner(page, `/closing?date=${yesterday}`)
  await expect(page.getByTestId('cashier-day')).toContainText(dayLabel(yesterday))
  // 封账不用人管：昨天过完 3 天自动封，状态行写明是哪天。
  await expect(page.getByTestId('auto-seal')).toHaveText(`${dayLabel(addDays(yesterday, 4)).split(' ')[0]}自动封账，封账后不可改价、撤单、补录`)
  const form = page.getByTestId('close-form')
  // 现金多点 5 元，其余照系统填。
  for (const line of preview.on_site) {
    await form.getByLabel(`${line.label}实点金额`, { exact: true }).fill(line.method === 'cash' ? plus(line.amount, 5) : line.amount)
  }
  // 差额一栏直接写结论：长款 ¥5 / 短款 ¥5 / 一致（设计审查 P1-11）。
  await expect(form.locator('tr[data-method="cash"]')).toContainText(`长款 ${yuan(5)}`)
  await expect(form.getByTestId('close-total')).toContainText(`长款 ${yuan(5)}`)
  const zeroLine = preview.on_site.find(l => l.method !== 'cash' && Number(l.amount) === 0)
  expect(zeroLine).toBeTruthy()
  // 两边都是 0 的方式差额写淡色「—」，不写「对上了」。
  await expect(form.locator(`tr[data-method="${zeroLine!.method}"] td`).nth(3)).toHaveText('—')
  await expect(page.getByTestId('close-brief')).toContainText(`长款 ${yuan(5)}`)
  // 两项对不上时只写几项和合计，每项差多少看表里。
  const other = preview.on_site.find(l => l.method !== 'cash')!
  await form.getByLabel(`${other.label}实点金额`, { exact: true }).fill(plus(other.amount, 2))
  await expect(page.getByTestId('close-brief')).toContainText(`2 项不一致，合计长款 ${yuan(7)}`)
  await form.getByLabel(`${other.label}实点金额`, { exact: true }).fill(other.amount)
  await expect(page.getByTestId('close-brief')).toContainText(`长款 ${yuan(5)}`)
  await page.getByPlaceholder('差异原因，例如：找零短少 5 元').fill('多收了一张五元')
  await confirmClose(page)
  await expect(page.getByText(/^已日结（.+，第 \d+ 版），1 项不一致$/)).toBeVisible()

  // 重新日结，这次都对上。
  await expect(form.getByLabel(`${cashLine.label}实点金额`, { exact: true })).toHaveValue(String(Number(plus(cashLine.amount, 5))))
  await form.getByLabel(`${cashLine.label}实点金额`, { exact: true }).fill(cashLine.amount)
  await expect(page.getByTestId('close-brief')).toContainText('须重新日结')
  await confirmClose(page)
  await expect(page.getByText(/^已日结（.+，第 \d+ 版），全部一致$/)).toBeVisible()
  await expect(form.locator('tr[data-method="cash"]')).toContainText('一致')
  await expect(form.getByTestId('close-total')).toContainText('一致')
  await expect(page.getByTestId('close-brief')).not.toContainText('须重新日结')

  await page.getByTestId('close-versions-toggle').click()
  const versions = page.getByTestId('close-versions')
  await expectTexts(versions, '第 2 版', '第 1 版', `现金 +${yuan(5)}`)
})

// 那天有营业时要先日结才能封：照系统的数填上。
async function fillAsSystem(page: Page, token: string, date: string) {
  const preview = await api<{ on_site: Line[] }>(token, 'preview_day_close', { date })
  for (const line of preview.on_site) await page.getByTestId('close-form').getByLabel(`${line.label}实点金额`, { exact: true }).fill(line.amount)
}

test('提前封账到一个月前那天，只有下一天能接着封，老板写原因撤销 @closing', async ({ page, browser }) => {
  const { token, today } = await setup()
  const day = addDays(today, -30)
  const next = addDays(today, -29)
  const later = addDays(today, -28)
  // 让这一天有营业，要先日结才给「提前封账」；30 天以外补录要先放开补录天数上限。
  await api(token, 'change_setting', { key: 'backfill_max_days', value: 31, effective_from: today })
  const shop = await seedShop('封账')
  const order = await openOrder(shop.token, { customerId: shop.customer.id, itemId: shop.item.id, staffId: shop.staff.id, paper_date: day })
  await checkoutOrder(shop.token, order.id, cash('88.00'))
  const sealButton = page.getByRole('button', { name: '提前封账', exact: true })
  const writes: string[] = []
  page.on('request', (request) => {
    const op = request.url().split('/').pop()!
    if (op === 'close_day' || op === 'seal_day') writes.push(op)
  })

  await loginOwner(page, `/closing?date=${day}`)
  const sealedThrough = page.getByTestId('sealed-through')
  await expect(sealedThrough).toHaveCount(0)
  await expect(page.getByTestId('close-form')).toBeVisible()
  await expect(sealButton).toHaveCount(0)
  await fillAsSystem(page, token, day)
  await confirmClose(page)
  await sealButton.click()
  const confirm = page.getByRole('dialog', { name: `提前封账到${shortDate(day)}`, exact: true })
  await expect(confirm).toContainText('首次封账')
  await confirm.getByRole('button', { name: '封账', exact: true }).click()
  await expect(page.getByText(`已封账，${shortDate(day)}及之前的账目已锁定`, { exact: true })).toBeVisible()
  expect(writes).toEqual(['close_day', 'seal_day'])
  await expect(sealedThrough).toContainText(`已封账至${shortDate(day)}`)
  // 封了的日子不能再日结，也不能再封；格子换成存下的数。
  await expect(page.getByTestId('closed-state')).toHaveText('已封账')
  await expect(sealButton).toHaveCount(0)
  await expect(page.getByTestId('close-form').getByRole('textbox')).toHaveCount(0)

  // 只有紧接着的下一天能封。
  await page.getByRole('button', { name: '后一天', exact: true }).click()
  await expect(page.getByTestId('cashier-day')).toContainText(dayLabel(next))
  await expect(sealButton).toBeVisible()
  await page.getByRole('button', { name: '后一天', exact: true }).click()
  await expect(page.getByTestId('cashier-day')).toContainText(dayLabel(later))
  await expect(page.getByTestId('close-form')).toBeVisible()
  await expect(sealButton).toHaveCount(0)

  // 店长能封，不能撤销。
  const manager = await hire('店长')
  const managerPage = await browser.newPage()
  await login(managerPage, manager.account, manager.password)
  await managerPage.goto(`/closing?date=${next}`)
  await expect(managerPage.getByRole('button', { name: '提前封账', exact: true })).toBeVisible()
  await managerPage.goto(`/closing?date=${day}`)
  await expect(managerPage.getByTestId('sealed-through')).toContainText(`已封账至${shortDate(day)}`)
  await expect(managerPage.getByRole('button', { name: '撤销封账', exact: true })).toHaveCount(0)
  await managerPage.close()

  await page.goto(`/closing?date=${day}`)
  await page.getByRole('button', { name: '撤销封账', exact: true }).click()
  const unseal = page.getByRole('dialog', { name: `撤销${shortDate(day)}的封账`, exact: true })
  await unseal.getByRole('button', { name: '撤销封账', exact: true }).click()
  await expect(page.getByText('请填写撤销封账的原因', { exact: true })).toBeVisible()
  await unseal.getByLabel('原因').fill('端到端测试撤销')
  await unseal.getByRole('button', { name: '撤销封账', exact: true }).click()
  await expect(sealedThrough).toHaveCount(0)
  await expect(page.getByTestId('closed-state')).toHaveText('已日结')
})

test('无营业日的实点和备注要单独保存，清零可以直接提前封账 @closing', async ({ page }) => {
  const { today } = await setup()
  const day = addDays(today, -400)
  const writes: string[] = []
  page.on('request', (request) => {
    const op = request.url().split('/').pop()!
    if (op === 'close_day' || op === 'seal_day') writes.push(op)
  })
  await loginOwner(page, `/closing?date=${day}`)
  const cashInput = page.getByLabel('现金实点金额', { exact: true })
  const note = page.getByLabel('备注', { exact: true })
  const save = page.getByRole('button', { name: '保存日结', exact: true })
  const seal = page.getByRole('button', { name: '提前封账', exact: true })
  const confirm = page.getByRole('dialog', { name: /^提前封账到/ })

  await cashInput.fill('50')
  await expect(save).toBeVisible()
  await expect(seal).toHaveCount(0)
  // 无营业又没差额时备注框收起；先在有差额时写下备注，实点改回 0 后备注仍在、仍要先保存。
  await note.fill('有一笔待核对')
  await cashInput.fill('0.00')
  await expect(save).toBeVisible()
  await note.fill('  ')
  await expect(note).toHaveCount(0)
  await seal.click()
  await confirm.getByRole('button', { name: '取消' }).click()
  await expect(confirm).toHaveCount(0)
  expect(writes).toEqual([])

  await cashInput.fill('50')
  await note.fill('现场多了 50 元')
  await save.click()
  await expect(page.getByTestId('close-versions-toggle')).toHaveText('日结记录 1 版')
  await expect(confirm).toHaveCount(0)
  await seal.click()
  await expectTexts(confirm, '现金 +¥50', '现场多了 50 元')
  await confirm.getByRole('button', { name: '取消' }).click()
  await expect(confirm).toHaveCount(0)
  expect(writes).toEqual(['close_day'])
})

test('日结已保存但详情没读到，重试只核对，不重复日结也不弹封账 @closing', async ({ page }) => {
  const { token, today } = await setup()
  const day = addDays(today, -1)
  await businessYesterday(today)
  const writes: string[] = []
  page.on('request', (request) => {
    const op = request.url().split('/').pop()!
    if (op === 'close_day' || op === 'seal_day') writes.push(op)
  })
  await loginOwner(page, `/closing?date=${day}`)
  await fillAsSystem(page, token, day)
  // 没有差额时备注收着，点了才写。
  await page.getByRole('button', { name: '添加备注' }).or(page.getByLabel('备注', { exact: true })).first().click()
  const note = page.getByLabel('备注', { exact: true })
  await note.fill('核对实点后保存')
  await page.route('**/api/ops/get_day_close', route => route.fulfill({ status: 503, json: { detail: '暂时无法核对日结' } }), { times: 1 })
  await confirmClose(page)
  const failed = page.getByTestId('load-error')
  await expect(failed).toContainText('日结已保存')
  await expect(page.getByRole('dialog', { name: /^提前封账到/ })).toHaveCount(0)
  await expect(page.getByRole('button', { name: '提前封账', exact: true })).toHaveCount(0)
  await failed.getByRole('button', { name: '重试' }).click()
  await expect(note).toHaveValue('核对实点后保存')
  await expect(page.getByRole('button', { name: '提前封账', exact: true })).toBeVisible()
  expect(writes).toEqual(['close_day'])
})

test('没日结的日子写明还有几天并列出来，点一天跳过去', async ({ page }) => {
  const today = await getBusinessDate(await ownerToken())
  const days = [-5, -4, -3, -2].map(offset => addDays(today, offset))
  await page.route('**/api/ops/list_day_closes', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...await response.json(), items: [], business_days: days, sealed_through: null } })
  })
  // 不带日期的旧日结网址去最早那个没日结的日子。
  await loginOwner(page, '/closing')
  await expect(page).toHaveURL(new RegExp(`/cashier\\?date=${days[0]}`))
  const pending = page.getByTestId('pending-days')
  await expect(pending).toContainText('3 天')
  await pending.locator(`[data-pending-day="${days[1]}"]`).click()
  await expect(page).toHaveURL(new RegExp(`date=${days[1]}`))
  await page.getByTestId('day-today').click()
  await expect(pending).toContainText('4 天')
  // 「4 天」先照上次的摆出来，重新读的那次可能还在路上。
  await page.unrouteAll({ behavior: 'ignoreErrors' })
})
