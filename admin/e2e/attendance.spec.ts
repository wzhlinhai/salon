import { expect, test, type Locator, type Page } from '@playwright/test'
import { getBusinessDate, ownerToken } from './fixtures/seed'
import { addDays, choose, expectTexts, holdOp, loginOwner, loginRole, previousMonth, releaseStale } from './fixtures/ui'
import { api, apiLogin, hire, navLabels, uniqueSuffix } from './helpers'

// 考勤用例只改自己创建的员工、班次和指定，不影响其他 spec 读取门店级数据，放在默认项目运行。
function shortDate(date: string) {
  const [, monthNumber, day] = date.split('-')
  return `${Number(monthNumber)}月${Number(day)}日`
}

function shanghaiCalendarDate() {
  return new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai' }).format(new Date())
}

function tableRow(page: Page, testId: string, name: string) {
  return page.getByTestId(testId).locator('tbody tr').filter({ hasText: name })
}

async function expectCells(row: Locator, cells: [number, string][]) {
  for (const [index, text] of cells) await expect(row.locator('td').nth(index)).toHaveText(text)
}

async function confirmDialog(page: Page, name: string, button: string, opts: { texts?: string[], fill?: [string, string] } = {}) {
  const dialog = page.getByRole('dialog', { name, exact: true })
  for (const text of opts.texts ?? []) await expect(dialog).toContainText(text)
  if (opts.fill) await dialog.getByLabel(opts.fill[0], { exact: true }).fill(opts.fill[1])
  await dialog.getByRole('button', { name: button, exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function openShifts(page: Page) {
  await page.getByRole('button', { name: '班次', exact: true }).click()
  await expect(page.getByTestId('shifts-table')).toBeVisible()
}

async function showMonthOf(page: Page, date: string, currentMonth: string) {
  const targetMonth = date.slice(0, 7)
  if (targetMonth === currentMonth) return
  const input = page.getByLabel('月份', { exact: true })
  await input.fill(targetMonth)
  await expect(input).toHaveValue(targetMonth)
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

async function assignShift(page: Page, staffName: string, shiftName: string, effectiveFrom: string, today: string) {
  await tableRow(page, 'staff-shifts-table', staffName).getByRole('button', { name: '指定班次', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: `指定班次：${staffName}`, exact: true })
  await choose(page, dialog, '班次', shiftName)
  const date = dialog.getByLabel('生效日期', { exact: true })
  await expect(date).toHaveAttribute('min', today)
  await expect(date).toHaveValue(today)
  await date.fill(effectiveFrom)
  await dialog.getByRole('button', { name: '指定', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function addPunch(page: Page, staffName: string, date: string, time: string, reason: string, maxDate?: string) {
  await page.getByRole('button', { name: maxDate ? '补卡' : '给该员工补卡', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '补卡', exact: true })
  if (maxDate) {
    await choose(page, dialog, '员工', staffName)
    await expect(dialog.getByLabel('日期', { exact: true })).toHaveAttribute('max', maxDate)
  } else {
    const select = dialog.getByRole('combobox', { name: '员工', exact: true })
    await expect(select).toBeDisabled()
    await expect(select).toContainText(staffName)
  }
  await dialog.getByLabel('日期', { exact: true }).fill(date)
  await dialog.getByLabel('时间', { exact: true }).fill(time)
  if (maxDate) await expect(dialog.getByLabel('原因', { exact: true })).toHaveAttribute('maxlength', '100')
  await dialog.getByLabel('原因', { exact: true }).fill(reason)
  await dialog.getByRole('button', { name: '补卡', exact: true }).click()
  await expect(dialog).toHaveCount(0)
}

async function businessDate() {
  const token = await ownerToken()
  const today = await getBusinessDate(token)
  return { token, today, month: today.slice(0, 7) }
}

async function openWithStylist(page: Page) {
  const date = await businessDate()
  const staff = await hire('发型师')
  await loginOwner(page, '/attendance')
  return { ...date, staff }
}

test('班次可以新建、指定和停用', async ({ page }) => {
  const { token, today, staff } = await openWithStylist(page)
  const tomorrow = addDays(today, 1)
  const shiftName = `班次${uniqueSuffix()}`
  await openShifts(page)
  await createShift(page, shiftName, '08:00', '17:00')

  const shift = tableRow(page, 'shifts-table', shiftName)
  await expectCells(shift, [[1, '08:00'], [2, '17:00'], [3, '在用']])

  await assignShift(page, staff.name, `${shiftName} 08:00–17:00`, today, today)
  const staffShift = tableRow(page, 'staff-shifts-table', staff.name)
  await expect(staffShift.locator('td').nth(1)).toHaveText(`${shiftName} 08:00–17:00`)
  await assignShift(page, staff.name, `${shiftName} 08:00–17:00`, tomorrow, today)
  await expect(staffShift.locator('td').nth(2)).toContainText(`${shortDate(tomorrow)}起 ${shiftName} 08:00–17:00`)

  await shift.getByRole('button', { name: '停用', exact: true }).click()
  await confirmDialog(page, `停用班次「${shiftName}」？`, '停用', { texts: ['已经指定的员工照常执行'] })
  await expect(shift.locator('td').nth(3)).toHaveText('已停用')
  await expect(shift.getByRole('button', { name: '停用', exact: true })).toHaveCount(0)
  await expect(shift.locator('td').last()).toHaveText('')

  await staffShift.getByRole('button', { name: '指定班次', exact: true }).click()
  const assignDialog = page.getByRole('dialog', { name: `指定班次：${staff.name}`, exact: true })
  const shiftSelect = assignDialog.getByRole('combobox', { name: '班次', exact: true })
  const assignSave = assignDialog.getByRole('button', { name: '指定', exact: true })
  await expect(shiftSelect).toContainText('选择班次')
  await expect(assignSave).toBeDisabled()
  await shiftSelect.click()
  await expect(page.getByRole('option', { name: `${shiftName} 08:00–17:00`, exact: true })).toHaveCount(0)
  await page.getByRole('option', { name: '不按班次', exact: true }).click()
  await expect(assignSave).toBeEnabled()
  await assignSave.click()
  await expect(assignDialog).toHaveCount(0)
  await expect(staffShift.locator('td').nth(1)).toHaveText('不按班次')

  await api(token, 'deactivate_staff', { staff_id: staff.id })
  await page.reload()
  await openShifts(page)
  const departed = tableRow(page, 'staff-shifts-table', staff.name)
  await expect(departed).toContainText('（离职）')
  await expect(departed.getByRole('button', { name: '指定班次', exact: true })).toHaveCount(0)
})

test('补卡、核准、撤销和作废后统计更新', async ({ page }) => {
  const { today, month, staff } = await openWithStylist(page)
  const yesterday = addDays(today, -1)
  await expect(page.getByLabel('月份', { exact: true })).toHaveAttribute('max', today.slice(0, 7))
  await showMonthOf(page, yesterday, month)

  await addPunch(page, staff.name, yesterday, '10:00', '忘记打卡', shanghaiCalendarDate())
  const row = tableRow(page, 'attendance-table', staff.name)
  await expectCells(row, [[1, '1'], [4, '1 次']])
  await row.click()

  const detail = page.getByTestId('attendance-detail')
  const day = detail.locator(`[data-testid="attendance-day"][data-date="${yesterday}"]`)
  const approveBtn = day.getByRole('button', { name: '核准', exact: true })
  const revokeBtn = day.getByRole('button', { name: '撤销核准', exact: true })
  await expect(day.getByText('缺卡', { exact: true })).toBeVisible()
  await expect(approveBtn).toBeVisible()
  await approveBtn.click()
  await confirmDialog(page, '核准', '核准', { texts: [yesterday, '缺卡'], fill: ['原因', '确认补卡有效'] })
  await expectCells(row, [[4, ''], [5, '1 次']])
  await expect(day).toContainText('已核准 · 确认补卡有效')
  await expect(approveBtn).toHaveCount(0)
  await expect(revokeBtn).toBeVisible()

  await revokeBtn.click()
  await confirmDialog(page, '撤销核准', '撤销', { texts: [`撤销 ${yesterday} 的核准？`] })
  await expectCells(row, [[4, '1 次'], [5, '']])
  await expect(revokeBtn).toHaveCount(0)
  await expect(approveBtn).toBeVisible()

  await addPunch(page, staff.name, yesterday, '19:00', '补下班卡')
  await expect(day.getByText('缺卡', { exact: true })).toHaveCount(0)
  await expect(day).toContainText('下班：19:00')
  await expect(row.locator('td').nth(4)).toHaveText('')
  await expect(approveBtn).toHaveCount(0)
  const closingPunch = detail.getByTestId('attendance-punch').filter({ hasText: '19:00' })
  await expect(closingPunch).toContainText('补卡 · 补下班卡')
  await closingPunch.getByRole('button', { name: '作废', exact: true }).click()
  await confirmDialog(page, '作废补卡', '作废', { texts: ['补下班卡'], fill: ['作废原因', '补错了'] })
  await expect(closingPunch).toContainText('已作废 · 补错了')
  await expect(closingPunch.getByRole('button', { name: '作废', exact: true })).toHaveCount(0)
  await expect(row.locator('td').nth(4)).toHaveText('1 次')
  await expect(day.getByText('缺卡', { exact: true })).toBeVisible()
})

test('迟到按班次的上班时间计算', async ({ page }) => {
  const { today, staff } = await openWithStylist(page)
  const shiftName = `全天${uniqueSuffix()}`
  await openShifts(page)
  await createShift(page, shiftName, '00:00', '23:59')
  await page.getByRole('button', { name: '月度考勤', exact: true }).click()
  // 上海时区 00:01 在午夜后的前两分钟可能还是未来；这个用例假定不在那两分钟内运行。
  await addPunch(page, staff.name, today, '00:01', '早到打卡', shanghaiCalendarDate())
  const row = tableRow(page, 'attendance-table', staff.name)
  await expect(row.locator('td').nth(2)).toHaveText('')
  await openShifts(page)
  await assignShift(page, staff.name, `${shiftName} 00:00–23:59`, today, today)
  await page.getByRole('button', { name: '月度考勤', exact: true }).click()
  await expect(row.locator('td').nth(2)).toHaveText('1 次 / 1 分钟')
  await row.click()
  await expect(page.getByTestId('attendance-detail').locator(`[data-testid="attendance-day"][data-date="${today}"]`)).toContainText('迟到 1 分钟')
})

test('本人打卡不能作废', async ({ page }) => {
  const staff = await hire('发型师')
  await api(await apiLogin(staff.account, staff.password), 'clock_in', {})
  await loginOwner(page, '/attendance')
  await tableRow(page, 'attendance-table', staff.name).click()
  const punch = page.getByTestId('attendance-punch').filter({ hasText: '本人打卡' })
  await expect(punch).toBeVisible()
  await expect(punch.getByRole('button', { name: '作废', exact: true })).toHaveCount(0)
})

test('月度考勤的员工名可以用键盘打开明细', async ({ page }) => {
  const staff = await hire('发型师')
  await loginOwner(page, '/attendance')
  const name = tableRow(page, 'attendance-table', staff.name).getByRole('button', { name: staff.name, exact: true })
  await name.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByTestId('attendance-detail')).toBeVisible()
})

test('发型师没有考勤权限', async ({ page }) => {
  await loginRole(page, '发型师')
  expect(await navLabels(page)).not.toContain('考勤')
  await page.goto('/attendance')
  await expect(page).toHaveURL('/forbidden')
})

test('清空月份后重新选择会重新加载统计', async ({ page }) => {
  const { month, staff } = await openWithStylist(page)
  const input = page.getByLabel('月份', { exact: true })
  const row = tableRow(page, 'attendance-table', staff.name)
  await expect(row).toBeVisible()
  await input.fill('')
  await expect(input).toHaveValue('')
  await expect(row).toHaveCount(0)
  await expect(page.getByTestId('attendance-table')).toHaveAttribute('aria-busy', 'false')
  await input.fill(month)
  await expect(row).toBeVisible()
})

test('清空月份后丢弃迟到的旧统计', async ({ page }) => {
  const { month, staff } = await openWithStylist(page)
  const previous = previousMonth(month)
  const input = page.getByLabel('月份', { exact: true })
  const row = tableRow(page, 'attendance-table', staff.name)
  await expect(row).toBeVisible()

  const held = await holdOp(page, 'list_attendance_summary', { match: b => b.month === previous })
  await input.fill(previous)
  await held.ready
  await input.fill('')
  await expect(input).toHaveValue('')
  await expect(row).toHaveCount(0)
  await releaseStale(page, 'list_attendance_summary', held, b => b.month === previous)
  await expect(row).toHaveCount(0)
})

test('考勤明细切换员工后丢弃迟到的旧详情', async ({ page }) => {
  const { token, today, month } = await businessDate()
  const yesterday = addDays(today, -1)
  const [first, second] = [await hire('发型师'), await hire('发型师')]
  await api(token, 'add_punch', { staff_id: first.id, at: `${yesterday}T10:00:00+08:00`, reason: '甲专属' })
  await api(token, 'add_punch', { staff_id: second.id, at: `${yesterday}T10:00:00+08:00`, reason: '乙专属' })
  await loginOwner(page, '/attendance')
  await showMonthOf(page, yesterday, month)

  const held = await holdOp(page, 'get_staff_attendance', { match: b => b.staff_id === first.id })
  await tableRow(page, 'attendance-table', first.name).click()
  await held.ready
  await tableRow(page, 'attendance-table', second.name).click()
  const detail = page.getByTestId('attendance-detail')
  await expect(detail).toContainText('乙专属')
  await releaseStale(page, 'get_staff_attendance', held, b => b.staff_id === first.id)
  await expect(detail).toContainText('乙专属')
  await expect(detail).not.toContainText('甲专属')
})

test('同一员工的迟到旧明细不覆盖新明细', async ({ page }) => {
  const { today, month, staff } = await openWithStylist(page)
  const yesterday = addDays(today, -1)
  await showMonthOf(page, yesterday, month)
  await tableRow(page, 'attendance-table', staff.name).click()
  const detail = page.getByTestId('attendance-detail')
  await expect(detail.getByTestId('attendance-summary-line')).toBeVisible()

  const held = await holdOp(page, 'get_staff_attendance', { once: true, match: b => b.staff_id === staff.id })
  await addPunch(page, staff.name, yesterday, '10:00', '第一张')
  await held.ready
  await addPunch(page, staff.name, yesterday, '11:00', '第二张')
  await expect(detail.getByTestId('attendance-punch')).toHaveCount(2)
  await releaseStale(page, undefined, held)
  await expect(detail.getByTestId('attendance-punch')).toHaveCount(2)
  await expectTexts(detail, '第一张', '第二张')
})

test('班次列表迟到的旧响应不覆盖新班次', async ({ page }) => {
  const shiftName = `班次${uniqueSuffix()}`
  await loginOwner(page)
  const held = await holdOp(page, 'list_shifts', { once: true })
  await page.goto('/attendance')
  await held.ready
  await openShifts(page)
  await createShift(page, shiftName, '08:00', '17:00')
  const row = tableRow(page, 'shifts-table', shiftName)
  await expect(row).toBeVisible()
  await releaseStale(page, 'list_shifts', held)
  await expect(row).toBeVisible()
})

test('员工班次列表迟到的旧响应不覆盖新指定', async ({ page }) => {
  const { token, today } = await businessDate()
  const tomorrow = addDays(today, 1)
  const shiftName = `轮班${uniqueSuffix()}`
  await api(token, 'create_shift', { name: shiftName, start_time: '09:00', end_time: '18:00' })
  const staff = await hire('发型师')
  await loginOwner(page, '/attendance')
  await openShifts(page)
  const row = tableRow(page, 'staff-shifts-table', staff.name)
  await expect(row).toContainText('未指定')

  const held = await holdOp(page, 'list_staff_shifts', { once: true })
  await assignShift(page, staff.name, `${shiftName} 09:00–18:00`, today, today)
  await held.ready
  await assignShift(page, staff.name, `${shiftName} 09:00–18:00`, tomorrow, today)
  await expect(row.locator('td').nth(2)).toContainText(`${shortDate(tomorrow)}起 ${shiftName} 09:00–18:00`)
  await releaseStale(page, 'list_staff_shifts', held)
  await expect(row.locator('td').nth(2)).toContainText(`${shortDate(tomorrow)}起 ${shiftName} 09:00–18:00`)
})

test('考勤统计切月后丢弃迟到的旧统计', async ({ page }) => {
  const { today, month } = await businessDate()
  const previous = previousMonth(month)
  const staff = await hire('发型师')
  await api(await apiLogin(staff.account, staff.password), 'clock_in', {})
  await loginOwner(page, '/attendance')
  const row = tableRow(page, 'attendance-table', staff.name)
  await expect(row.locator('td').nth(1)).toHaveText('1')

  const held = await holdOp(page, 'list_attendance_summary', { match: b => b.month === previous })
  const input = page.getByLabel('月份', { exact: true })
  await expect(input).toHaveAttribute('max', month)
  await input.fill(previous)
  await held.ready
  await input.fill(month)
  await expect(row.locator('td').nth(1)).toHaveText('1')
  await releaseStale(page, 'list_attendance_summary', held, b => b.month === previous)
  await expect(row.locator('td').nth(1)).toHaveText('1')
  await expect(input).toHaveValue(month)
  await expect(input).toHaveAttribute('max', today.slice(0, 7))
})

test('考勤页营业日没读出来时原地给重试，重试后正常显示', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/get_settings', route => route.fulfill({ status: 500, json: { detail: '营业日读取失败' } }), { times: 1 })
  await page.goto('/attendance')
  const error = page.getByText('考勤加载失败', { exact: true })
  await expect(error).toBeVisible()
  await expect(page.getByText('营业日读取失败', { exact: true })).toBeVisible()
  await expect(page.getByTestId('attendance-table')).toHaveCount(0)
  await page.getByRole('button', { name: '重试', exact: true }).click()
  await expect(error).toHaveCount(0)
  await expect(page.getByTestId('attendance-table')).toBeVisible()
})
