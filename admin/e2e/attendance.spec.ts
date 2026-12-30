import { expect, test, type Page } from '@playwright/test'
import { getBusinessDate, ownerToken } from './fixtures/seed'
import { addDays, choose, expectTexts, holdOp, loginAs, loginOwner, previousMonth, pushRoute, releaseStale } from './fixtures/ui'
import { addMonths } from '../app/utils/report'
import { api, apiLogin, hire, showMonth, shownMonth, uniqueSuffix } from './helpers'

// 考勤用例只改自己创建的员工、班次和指定，不影响其他 spec 读取门店级数据，放在默认项目运行。
// 班次在设置里增停用；一个人的月历、补卡、核准和指定班次在员工详情；名册一行写出勤几天和异常。
function shanghaiCalendarDate() {
  return new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai' }).format(new Date())
}

const shiftRow = (page: Page, name: string) => page.locator(`[data-shift="${name}"]`)
const shiftField = (page: Page) => page.locator('[data-field="班次"]')
const detailOf = (page: Page) => page.getByTestId('attendance-detail')
const attendanceCell = (page: Page, name: string) => page.getByTestId('staff-row').filter({ hasText: name }).locator('td[data-col="attendance"]')

async function confirmDialog(page: Page, name: string, button: string, opts: { texts?: string[], fill?: [string, string] } = {}) {
  const dialog = page.getByRole('dialog', { name, exact: true })
  for (const text of opts.texts ?? []) await expect(dialog).toContainText(text)
  if (opts.fill) await dialog.getByLabel(opts.fill[0], { exact: true }).fill(opts.fill[1])
  await dialog.getByRole('button', { name: button, exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function createShift(page: Page, name: string, start: string, end: string) {
  await page.getByRole('button', { name: '新建班次', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '新建班次', exact: true })
  await dialog.getByLabel('名称', { exact: true }).fill(name)
  await dialog.getByLabel('上班时间', { exact: true }).fill(start)
  await dialog.getByLabel('下班时间', { exact: true }).fill(end)
  await dialog.getByRole('button', { name: '新建', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function openAssign(page: Page) {
  await shiftField(page).getByRole('button', { name: '指定班次', exact: true }).click()
  return page.getByRole('dialog', { name: '指定班次', exact: true })
}

async function assignShift(page: Page, shiftName: string, effectiveFrom: string, today: string) {
  const dialog = await openAssign(page)
  await choose(page, dialog, '班次', shiftName)
  const date = dialog.getByLabel('生效日期', { exact: true })
  await expect(date).toHaveAttribute('min', today)
  await expect(date).toHaveValue(today)
  await date.fill(effectiveFrom)
  await dialog.getByRole('button', { name: '指定', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function addPunch(page: Page, date: string, time: string, reason: string) {
  await detailOf(page).getByRole('button', { name: '补卡', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '补卡', exact: true })
  await expect(dialog.getByLabel('日期', { exact: true })).toHaveAttribute('max', shanghaiCalendarDate())
  await dialog.getByLabel('日期', { exact: true }).fill(date)
  await dialog.getByLabel('时间', { exact: true }).fill(time)
  await expect(dialog.getByLabel('原因', { exact: true })).toHaveAttribute('maxlength', '100')
  await dialog.getByLabel('原因', { exact: true }).fill(reason)
  await dialog.getByRole('button', { name: '补卡', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function businessDate() {
  const token = await ownerToken()
  const today = await getBusinessDate(token)
  return { token, today, month: today.slice(0, 7) }
}

const staffPage = (id: string, date: string) => `/staff/${id}?month=${date.slice(0, 7)}`

test('班次可以新建、指定和停用', async ({ page }) => {
  const { token, today } = await businessDate()
  const staff = await hire('发型师')
  const [, month, day] = addDays(today, 1).split('-').map(Number)
  const shiftName = `班次${uniqueSuffix()}`
  const label = `${shiftName} 08:00–17:00`
  await loginOwner(page, '/settings/shifts')
  await createShift(page, shiftName, '08:00', '17:00')
  await expect(shiftRow(page, shiftName)).toContainText('08:00–17:00')

  await page.goto(`/staff/${staff.id}`)
  await expect(shiftField(page)).toContainText('未指定')
  await assignShift(page, label, today, today)
  await expect(shiftField(page)).toContainText(label)
  await assignShift(page, label, addDays(today, 1), today)
  await expect(shiftField(page)).toContainText(`${month}月${day}日起 ${label}`)

  await page.goto('/settings/shifts')
  await shiftRow(page, shiftName).getByRole('button', { name: '停用', exact: true }).click()
  await confirmDialog(page, `停用班次「${shiftName}」？`, '停用', { texts: ['已指定的员工继续执行'] })
  await expect(shiftRow(page, shiftName)).toHaveCount(0)
  await page.getByRole('button', { name: /^已停用 \d+ 个$/ }).click()
  await expect(page.getByTestId('stopped-shifts').locator(`[data-shift="${shiftName}"]`)).toBeVisible()
  await expect(shiftRow(page, shiftName).getByRole('button')).toHaveCount(0)

  // 正在用的班次停用了：不预选，也不能再选它。
  await page.goto(`/staff/${staff.id}`)
  const dialog = await openAssign(page)
  const select = dialog.getByRole('combobox', { name: '班次', exact: true })
  await expect(select).toContainText('选择班次')
  await expect(dialog.getByRole('button', { name: '指定', exact: true })).toBeDisabled()
  await select.click()
  await expect(page.getByRole('option', { name: label, exact: true })).toHaveCount(0)
  await page.getByRole('option', { name: '不按班次', exact: true }).click()
  await dialog.getByRole('button', { name: '指定', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(shiftField(page)).toContainText('不按班次')

  // 停用的员工不再排班。
  await api(token, 'deactivate_staff', { staff_id: staff.id })
  await page.reload()
  await expect(page.getByTestId('attendance-summary-line')).toBeVisible()
  await expect(shiftField(page)).toHaveCount(0)
})

test('补卡、核准、撤销和作废后统计更新', async ({ page }) => {
  const { today } = await businessDate()
  const staff = await hire('发型师')
  const yesterday = addDays(today, -1)
  await loginOwner(page, staffPage(staff.id, yesterday))
  await addPunch(page, yesterday, '10:00', '忘记打卡')

  // 有没核对的异常就先打开那天。
  const detail = detailOf(page)
  const summary = detail.getByTestId('attendance-summary-line')
  const day = detail.getByTestId('attendance-picked')
  const approveBtn = day.getByRole('button', { name: '核准', exact: true })
  const revokeBtn = day.getByRole('button', { name: '撤销核准', exact: true })
  await expect(detail.locator(`[data-date="${yesterday}"]`)).toHaveAttribute('aria-pressed', 'true')
  await expect(detail.locator(`[data-date="${yesterday}"]`)).toContainText('缺卡')
  await expect(summary).toHaveText('出勤 1 天，缺卡 1 次')
  await approveBtn.click()
  await confirmDialog(page, '核准', '核准', { texts: ['缺卡'], fill: ['原因', '确认补卡有效'] })
  await expect(summary).toHaveText('出勤 1 天，已核准 1 次')
  await expect(day).toContainText('已核准，确认补卡有效')
  await expect(approveBtn).toHaveCount(0)

  await revokeBtn.click()
  await confirmDialog(page, '撤销核准', '撤销', { texts: [`撤销 ${Number(yesterday.slice(5, 7))}月${Number(yesterday.slice(8))}日 的核准？`] })
  await expect(summary).toHaveText('出勤 1 天，缺卡 1 次')
  await expect(revokeBtn).toHaveCount(0)
  await expect(approveBtn).toBeVisible()

  await addPunch(page, yesterday, '19:00', '补下班卡')
  await expect(day).toContainText('下班 19:00')
  await expect(summary).toHaveText('出勤 1 天')
  await expect(approveBtn).toHaveCount(0)
  await expect(revokeBtn).toHaveCount(0)
  const closingPunch = day.getByTestId('attendance-punch').filter({ hasText: '19:00' })
  await expect(closingPunch).toContainText('补卡，补下班卡')
  await closingPunch.getByRole('button', { name: '作废', exact: true }).click()
  await confirmDialog(page, '作废补卡', '作废', { texts: ['补下班卡'], fill: ['作废原因', '补错了'] })
  await expect(closingPunch).toContainText('已作废，补错了')
  await expect(closingPunch.getByRole('button', { name: '作废', exact: true })).toHaveCount(0)
  await expect(summary).toHaveText('出勤 1 天，缺卡 1 次')

  // 名册上同一个月也写着这处异常。
  await page.goto(`/staff?month=${yesterday.slice(0, 7)}`)
  await expect(attendanceCell(page, staff.name)).toHaveText('1 天')
  // 要核对的只写在上面那一栏，人多时先列 4 位。
  const odd = page.getByTestId('attendance-odd')
  if (await odd.getByTestId('show-all').isVisible()) await odd.getByTestId('show-all').click()
  await expect(odd.getByRole('listitem').filter({ hasText: staff.name })).toContainText('缺卡 1 次')
})

test('迟到按班次的上班时间计算', async ({ page }) => {
  const { token, today } = await businessDate()
  const staff = await hire('发型师')
  const shiftName = `全天${uniqueSuffix()}`
  await api(token, 'create_shift', { name: shiftName, start_time: '00:00', end_time: '23:59' })
  await loginOwner(page, `/staff/${staff.id}`)
  // 上海时区 00:01 在午夜后的前两分钟可能还是未来；这个用例假定不在那两分钟内运行。
  await addPunch(page, today, '00:01', '早到打卡')
  const summary = page.getByTestId('attendance-summary-line')
  await expect(summary).toContainText('出勤 1 天')
  await expect(summary).not.toContainText('迟到')
  await assignShift(page, `${shiftName} 00:00–23:59`, today, today)
  await expect(summary).toContainText('迟到 1 次共 1 分钟')
  const day = detailOf(page).locator(`[data-date="${today}"]`)
  if (await day.getAttribute('aria-pressed') !== 'true') await day.click()
  await expect(page.getByTestId('attendance-picked')).toContainText('迟到 1 分钟')
})

test('本人打卡不能作废', async ({ page }) => {
  const { today } = await businessDate()
  const staff = await hire('发型师')
  await api(await apiLogin(staff.account, staff.password), 'clock_in', {})
  await loginOwner(page, `/staff/${staff.id}`)
  const day = detailOf(page).locator(`[data-date="${today}"]`)
  await expect(day).toBeVisible()
  if (await day.getAttribute('aria-pressed') !== 'true') await day.click()
  const punch = page.getByTestId('attendance-punch').filter({ hasText: '本人打卡' })
  await expect(punch).toBeVisible()
  await expect(punch.getByRole('button', { name: '作废', exact: true })).toHaveCount(0)
})

test('名册上的员工名可以用键盘打开明细', async ({ page }) => {
  const staff = await hire('发型师')
  await loginOwner(page, '/staff')
  await page.getByTestId('staff-list').getByRole('link', { name: staff.name, exact: true }).focus()
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(`/staff/${staff.id}`)
  await expect(detailOf(page)).toBeVisible()
})

test('发型师打开旧考勤网址只看得到自己的业绩', async ({ page }) => {
  const staff = await hire('发型师')
  await loginAs(page, staff)
  await page.goto('/attendance')
  await expect(page).toHaveURL(`/staff/${staff.id}`)
  await expect(page.getByTestId('staff-month')).toBeVisible()
  await expect(detailOf(page)).toHaveCount(0)
  await expect(page.getByTestId('payroll-detail')).toHaveCount(0)
})

test('月份打到一半或晚于本月时不动页面', async ({ page }) => {
  const { month } = await businessDate()
  const staff = await hire('发型师')
  await loginOwner(page, '/staff')
  const row = page.getByTestId('staff-row').filter({ hasText: staff.name })
  await expect(row).toBeVisible()
  await shownMonth(page).click()
  const box = page.getByRole('textbox', { name: '月份', exact: true })
  await expect(box).toHaveAttribute('max', month)
  for (const typed of ['', '2026-', addMonths(month, 1)]) {
    await box.fill(typed)
    await box.press('Enter')
    await expect(box).toBeVisible()
    await expect(shownMonth(page)).toHaveAttribute('data-month', month)
    await expect(row).toBeVisible()
  }
  await page.keyboard.press('Escape')
  await expect(box).toHaveCount(0)
  await expect(row).toBeVisible()
})

test('考勤明细切换员工后丢弃迟到的旧详情', async ({ page }) => {
  const { token, today } = await businessDate()
  const yesterday = addDays(today, -1)
  const [first, second] = [await hire('发型师'), await hire('发型师')]
  await api(token, 'add_punch', { staff_id: first.id, at: `${yesterday}T10:00:00+08:00`, reason: '甲专属' })
  await api(token, 'add_punch', { staff_id: second.id, at: `${yesterday}T10:00:00+08:00`, reason: '乙专属' })
  await loginOwner(page)
  const held = await holdOp(page, 'get_staff_attendance', { match: b => b.staff_id === first.id })
  await page.goto(staffPage(first.id, yesterday))
  await held.ready
  await pushRoute(page, staffPage(second.id, yesterday))
  await expect(detailOf(page)).toContainText('乙专属')
  await releaseStale(page, 'get_staff_attendance', held, b => b.staff_id === first.id)
  await expect(detailOf(page)).toContainText('乙专属')
  await expect(detailOf(page)).not.toContainText('甲专属')
})

test('员工详情切月后又切回来，考勤丢弃迟到的旧月份', async ({ page }) => {
  const { month } = await businessDate()
  const previous = previousMonth(month)
  const staff = await hire('发型师')
  await api(await apiLogin(staff.account, staff.password), 'clock_in', {})
  await loginOwner(page, `/staff/${staff.id}`)
  const summary = page.getByTestId('attendance-summary-line')
  await expect(summary).toContainText('出勤 1 天')

  const held = await holdOp(page, 'get_staff_attendance', { match: b => b.month === previous })
  await showMonth(page, previous)
  await held.ready
  await showMonth(page, month)
  await expect(summary).toContainText('出勤 1 天')
  await releaseStale(page, 'get_staff_attendance', held, b => b.month === previous)
  await expect(summary).toContainText('出勤 1 天')
})

test('同一员工的迟到旧明细不覆盖新明细', async ({ page }) => {
  const { today } = await businessDate()
  const staff = await hire('发型师')
  const yesterday = addDays(today, -1)
  await loginOwner(page, staffPage(staff.id, yesterday))
  await expect(page.getByTestId('attendance-summary-line')).toBeVisible()

  const held = await holdOp(page, 'get_staff_attendance', { once: true, match: b => b.staff_id === staff.id })
  await addPunch(page, yesterday, '10:00', '第一张')
  await held.ready
  await addPunch(page, yesterday, '11:00', '第二张')
  await expect(page.getByTestId('attendance-punch')).toHaveCount(2)
  await releaseStale(page, undefined, held)
  await expect(page.getByTestId('attendance-punch')).toHaveCount(2)
  await expectTexts(detailOf(page), '第一张', '第二张')
})

test('班次列表迟到的旧响应不覆盖新班次', async ({ page }) => {
  const shiftName = `班次${uniqueSuffix()}`
  await loginOwner(page)
  const held = await holdOp(page, 'list_shifts', { once: true })
  await page.goto('/settings/shifts')
  await held.ready
  await createShift(page, shiftName, '08:00', '17:00')
  await expect(shiftRow(page, shiftName)).toBeVisible()
  await releaseStale(page, 'list_shifts', held)
  await expect(shiftRow(page, shiftName)).toBeVisible()
})

test('员工班次迟到的旧响应不覆盖新指定', async ({ page }) => {
  const { token, today } = await businessDate()
  const tomorrow = addDays(today, 1)
  const shiftName = `轮班${uniqueSuffix()}`
  const label = `${shiftName} 09:00–18:00`
  await api(token, 'create_shift', { name: shiftName, start_time: '09:00', end_time: '18:00' })
  const staff = await hire('发型师')
  await loginOwner(page, `/staff/${staff.id}`)
  await expect(shiftField(page)).toContainText('未指定')

  const held = await holdOp(page, 'list_staff_shifts', { once: true })
  await assignShift(page, label, today, today)
  await held.ready
  await assignShift(page, label, tomorrow, today)
  await expect(shiftField(page)).toContainText(`日起 ${label}`)
  await releaseStale(page, 'list_staff_shifts', held)
  await expect(shiftField(page)).toContainText(`日起 ${label}`)
})

test('名册切月后又切回来，丢弃迟到的旧月份', async ({ page }) => {
  const { month } = await businessDate()
  const previous = previousMonth(month)
  const staff = await hire('发型师')
  await api(await apiLogin(staff.account, staff.password), 'clock_in', {})
  await loginOwner(page, '/staff')
  const cell = attendanceCell(page, staff.name)
  await expect(cell).toContainText('1 天')

  const held = await holdOp(page, 'list_attendance_summary', { match: b => b.month === previous })
  await showMonth(page, previous)
  await held.ready
  await showMonth(page, month)
  await expect(cell).toContainText('1 天')
  await releaseStale(page, 'list_attendance_summary', held, b => b.month === previous)
  await expect(cell).toContainText('1 天')
  await expect(shownMonth(page)).toHaveAttribute('data-month', month)
})

test('员工页营业日没读出来时原地给重试，重试后正常显示', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/get_settings', route => route.fulfill({ status: 500, json: { detail: '营业日读取失败' } }), { times: 1 })
  await page.goto('/staff')
  const error = page.getByTestId('load-error')
  await expectTexts(error, '员工加载失败', '营业日读取失败')
  await expect(page.getByTestId('staff-list')).toHaveCount(0)
  await error.getByRole('button', { name: '重试', exact: true }).click()
  await expect(error).toHaveCount(0)
  await expect(page.getByTestId('staff-list')).toBeVisible()
})
