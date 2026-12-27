import { expect, test, type Page } from '@playwright/test'
import type { components } from '../app/utils/api'
import { createItem, createPosition, createStaff, getBusinessDate, ownerToken } from './fixtures/seed'
import { addDays, choose, expectTexts, holdOp, loginOwner, loginRole, releaseStale } from './fixtures/ui'
import { api, uniqueSuffix } from './helpers'

type Schema = components['schemas']
type View = Schema['CommissionSchemeVersionView']
const empty: Schema['CommissionScheme'] = { rules: [], overrides: [], excluded_staff: [] }

async function seed(percent = '11.00') {
  const token = await ownerToken()
  const today = await getBusinessDate(token)
  const list = await api<Schema['CommissionSchemeVersionList']>(token, 'list_commission_scheme_versions', { limit: 1 })
  const date = [today, list.versions[0]?.effective_from ?? ''].sort().at(-1)!
  const scheme: Schema['CommissionScheme'] = {
    ...empty,
    rules: [{ source: 'item', base: 'paid', by_position: false, by_designated: false, by_member: false, cells: [{ percent }] }]
  }
  const version = await api<View>(token, 'save_commission_scheme', { effective_from: date, scheme })
  return { token, version, today }
}

async function openEditor(page: Page) {
  await expect(page.getByTestId('scheme-detail')).toBeVisible()
  await expect(page.getByText('加载中', { exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改提成方案', exact: true })
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  return dialog
}

async function saved(page: Page) {
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/save_commission_scheme'))
  await page.getByRole('dialog', { name: '修改提成方案', exact: true }).getByRole('button', { name: '保存', exact: true }).click()
  const result = await response
  expect(result.status()).toBe(200)
  const view = await result.json() as View
  await expect(page.getByText(`已保存版本 ${view.version}，${view.effective_from} 起执行`, { exact: true })).toBeVisible()
  await expect(page.getByRole('dialog', { name: '修改提成方案', exact: true })).toHaveCount(0)
  await expect(page.getByTestId('scheme-detail')).toContainText(`版本 ${view.version}`)
  return view
}

async function openVersions(page: Page) {
  await page.getByTestId('versions-toggle').click()
}

// API 返回的 refs 仅用于显示；这里去掉 refs，逐字段核对 UI 写入的方案。
function inputScheme(view: View): Schema['CommissionScheme'] {
  return {
    rules: view.scheme.rules.map(r => ({ ...r, cells: r.cells.map(({ position: _position, ...c }) => c) })),
    overrides: view.scheme.overrides.map(({ staff: _staff, item: _item, position: _position, category: _category, ...o }) => o),
    excluded_staff: view.scheme.excluded_staff.map(s => s.staff_id)
  }
}

test('提成空态按按钮名指引新建方案', async ({ page }) => {
  await loginOwner(page)
  await page.route('**/api/ops/list_commission_scheme_versions', route => route.fulfill({ json: { versions: [] } }))
  await page.route('**/api/ops/get_commission_scheme', route => route.fulfill({ status: 404, json: { detail: '没有提成方案' } }))
  await page.goto('/settings/commission')
  await expect(page.getByText('暂无提成方案，当前不计提成', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '新建方案', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '新建提成方案', exact: true })).toBeVisible()
})

test('老板新建方案', async ({ page }) => {
  const { token, today } = await seed()
  const suffix = uniqueSuffix()
  const first = await createPosition(token, `大工${suffix}`)
  const second = await createPosition(token, `助理${suffix}`)
  const staff = await createStaff(token, `提成员工${suffix}`, suffix)
  await createItem(token, { name: `提成项目${suffix}`, price: '100.00' })
  // 从空方案开始，避免先前运行留下的规则影响本次表单。
  const list = await api<Schema['CommissionSchemeVersionList']>(token, 'list_commission_scheme_versions', { limit: 1 })
  await api(token, 'save_commission_scheme', { effective_from: list.versions[0]!.effective_from, scheme: empty })
  await loginOwner(page, '/settings/commission')
  const dialog = await openEditor(page)
  const item = dialog.locator('[data-rule=item]')
  await item.getByRole('switch', { name: '按项目业绩计提成', exact: true }).click()
  await choose(page, item, '计提基数', '实收（折后价）')
  await item.getByRole('checkbox', { name: '按岗位', exact: true }).click()
  const firstCell = item.locator(`[data-position="${first.id}"]`)
  const secondCell = item.locator(`[data-position="${second.id}"]`)
  await choose(page, firstCell, '数值类型', '比例')
  await firstCell.getByLabel('比例', { exact: true }).fill('10.00')
  await choose(page, secondCell, '数值类型', '阶梯')
  await choose(page, secondCell, '阶梯方式', '超额累进')
  await secondCell.getByLabel('档比例', { exact: true }).nth(0).fill('10.00')
  await secondCell.getByLabel('起点', { exact: true }).nth(1).fill('10000.00')
  await secondCell.getByLabel('档比例', { exact: true }).nth(1).fill('15.00')
  const sale = dialog.locator('[data-rule=sale]')
  await sale.getByRole('switch').click()
  await choose(page, sale, '数值类型', '固定金额')
  await sale.getByLabel('固定金额', { exact: true }).fill('5.00')
  await dialog.getByRole('button', { name: '添加约定', exact: true }).click()
  const override = dialog.getByTestId('override-row')
  await choose(page, override, '员工', staff.name)
  await override.getByLabel('比例', { exact: true }).fill('20.00')
  await choose(page, dialog, '不计提成的员工', staff.name)
  await page.keyboard.press('Escape')
  const min = await dialog.getByLabel('生效日期').getAttribute('min')
  expect(min! >= today).toBe(true)
  await expect(dialog.getByLabel('生效日期')).toHaveValue(min!)
  const result = await saved(page)
  await openVersions(page)
  const top = page.locator('[data-version]').first()
  await expect(top).toHaveAttribute('data-version', String(result.version))
  await expectTexts(top, result.saved_by.name, result.effective_from > today ? '已安排' : '执行中')
  const detail = page.getByTestId('scheme-detail')
  for (const text of ['实收（折后价）', first.name, second.name, '10%', '每段按各自的档算', '满 ¥10,000 15%', '固定 ¥5', '20%', staff.name]) await expect(detail).toContainText(text)
  const actual = await api<View>(token, 'get_commission_scheme', { version: result.version })
  expect(inputScheme(actual)).toEqual({
    rules: [
      { source: 'item', base: 'paid', by_position: true, by_designated: false, by_member: false, cells: [
        { position_id: first.id, percent: '10.00' },
        { position_id: second.id, tiers: { mode: 'progressive', levels: [{ from: '0.00', percent: '10.00' }, { from: '10000.00', percent: '15.00' }] } }
      ] },
      { source: 'sale', base: 'performance', by_position: false, by_designated: false, by_member: false, cells: [{ fixed_amount: '5.00' }] }
    ], overrides: [{ source: 'item', staff_id: staff.id, percent: '20.00' }], excluded_staff: [staff.id]
  })
})

test('保存岗位×类别覆盖并在详情显示名称', async ({ page }) => {
  const { token, version } = await seed()
  const suffix = uniqueSuffix()
  const position = await createPosition(token, `类别岗位${suffix}`)
  const category = await api<Schema['ItemCategory']>(token, 'create_item_category', { name: `类别${suffix}`, performance_ratio: 90 })
  await createItem(token, { name: `类别项目${suffix}`, price: '100.00', category_id: category.id })
  await loginOwner(page, '/settings/commission')
  const dialog = await openEditor(page)
  await dialog.getByRole('button', { name: '添加约定', exact: true }).click()
  const row = dialog.getByTestId('override-row')
  await choose(page, row, '目标', '岗位 × 类别')
  const source = row.getByRole('combobox', { name: '来源', exact: true })
  await expect(source).toContainText('项目业绩')
  await source.click()
  await expect(page.getByRole('option', { name: '销售业绩', exact: true })).toHaveCount(0)
  await page.keyboard.press('Escape')
  await choose(page, row, '岗位', position.name)
  await choose(page, row, '类别', category.name)
  await choose(page, row, '数值类型', '固定金额')
  await row.getByLabel('固定金额', { exact: true }).fill('3.00')
  const result = await saved(page)
  const detail = page.getByTestId('scheme-detail')
  await expectTexts(detail, `${position.name} × ${category.name}`, '固定 ¥3')
  const actual = await api<View>(token, 'get_commission_scheme', { version: result.version })
  expect(inputScheme(actual).overrides).toContainEqual({ source: 'item', position_id: position.id, category_id: category.id, fixed_amount: '3.00' })
  expect(inputScheme(actual).rules).toEqual(inputScheme(version).rules)
  await openEditor(page)
  const again = await saved(page)
  const reopened = await api<View>(token, 'get_commission_scheme', { version: again.version })
  expect(inputScheme(reopened).overrides).toContainEqual({ source: 'item', position_id: position.id, category_id: category.id, fixed_amount: '3.00' })
  await expect(page.getByTestId('scheme-detail')).toContainText(`${position.name} × ${category.name}`)
})

test('编辑提成方案时迟到的类别列表不覆盖重开后的选项', async ({ page }) => {
  const { token } = await seed()
  await loginOwner(page, '/settings/commission')
  await expect(page.getByTestId('scheme-detail')).toBeVisible()
  const suffix = uniqueSuffix()
  const gate = await holdOp(page, 'list_item_categories', { once: true })
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  await gate.ready
  const later = await api<Schema['ItemCategory']>(token, 'create_item_category', { name: `后建类别${suffix}`, performance_ratio: 100 })
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改提成方案', exact: true })
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  gate.release()
  // eslint-disable-next-line no-restricted-syntax -- 旧响应没有可观察状态变化，等回调执行后核对类别选项。
  await page.waitForTimeout(500)
  await dialog.getByRole('button', { name: '添加约定', exact: true }).click()
  const row = dialog.getByTestId('override-row')
  await choose(page, row, '目标', '岗位 × 类别')
  await row.getByRole('combobox', { name: '类别', exact: true }).click()
  await expect(page.getByRole('option', { name: later.name, exact: true })).toBeVisible()
})

test('关闭修改方案后重开不保留类别加载状态', async ({ page }) => {
  await seed()
  await loginOwner(page, '/settings/commission')
  await expect(page.getByTestId('scheme-detail')).toBeVisible()
  const gate = await holdOp(page, 'list_item_categories', { once: true })
  let positionCalls = 0
  await page.route('**/api/ops/list_positions', async (route) => {
    positionCalls++
    if (positionCalls === 2) {
      await route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ detail: '岗位加载失败' }) })
    } else await route.continue()
  })
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  await gate.ready
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改提成方案', exact: true })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByTestId('list-skeleton')).toHaveCount(0)
  gate.release()
})

test('类别列表断网后复位加载状态并可重试', async ({ page }) => {
  await seed()
  await loginOwner(page, '/settings/commission')
  await expect(page.getByTestId('scheme-detail')).toBeVisible()
  let calls = 0
  await page.route('**/api/ops/list_item_categories', async (route) => {
    calls++
    if (calls === 1) {
      await route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ detail: '类别加载失败' }) })
    } else await route.continue()
  })
  const dialog = page.getByRole('dialog', { name: '修改提成方案', exact: true })
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  await expect(page.getByText('类别加载失败', { exact: true })).toBeVisible()
  await expect(dialog.getByTestId('list-skeleton')).toHaveCount(0)
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: '修改方案', exact: true }).click()
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  await expect(dialog.getByTestId('list-skeleton')).toHaveCount(0)
  expect(calls).toBeGreaterThanOrEqual(2)
})

test('安排下一版并查看历史', async ({ page }) => {
  const { version, today } = await seed('12.00')
  await loginOwner(page, '/settings/commission')
  // 选中的旧版与最新版本不同，编辑仍应读取最新版本。
  const dialog = await openEditor(page)
  const percent = dialog.locator('[data-rule=item]').getByLabel('比例', { exact: true })
  await expect(percent).toHaveValue('12.00')
  const expectedMin = version.effective_from > today ? version.effective_from : today
  await expect(dialog.getByLabel('生效日期')).toHaveAttribute('min', expectedMin)
  const tomorrow = addDays(expectedMin, 1)
  await dialog.getByLabel('生效日期').fill(tomorrow)
  await percent.fill('18.00')
  const next = await saved(page)
  await openVersions(page)
  await expect(page.locator(`[data-version="${next.version}"]`)).toContainText('已安排')
  await page.getByRole('button', { name: `版本 ${version.version}`, exact: true }).click()
  await expect(page.getByTestId('scheme-detail')).toContainText('12%')
  await expect(page.getByTestId('scheme-detail')).not.toContainText('18%')
  const latestEditor = await openEditor(page)
  await expect(latestEditor.getByLabel('生效日期')).toHaveAttribute('min', tomorrow)
  await expect(latestEditor.getByLabel('生效日期')).toHaveValue(tomorrow)
  await expect(latestEditor.locator('[data-rule=item]').getByLabel('比例', { exact: true })).toHaveValue('18.00')
})

test('服务器拒绝时显示提示', async ({ page }) => {
  const { token, version } = await seed()
  await loginOwner(page, '/settings/commission')
  const dialog = await openEditor(page)
  const item = dialog.locator('[data-rule=item]')
  await choose(page, item, '数值类型', '阶梯')
  const levels = item.getByTestId('tier-level')
  await expect(levels.first().getByLabel('起点', { exact: true })).toBeDisabled()
  await expect(levels.first().getByRole('button', { name: '删除', exact: true })).toHaveCount(0)
  await expect(levels.nth(1).getByRole('button', { name: '删除', exact: true })).toBeVisible()
  await item.getByLabel('档比例').nth(0).fill('10.00')
  await item.getByLabel('起点', { exact: true }).nth(1).fill('0.00')
  await item.getByLabel('档比例').nth(1).fill('15.00')
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/save_commission_scheme'))
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  expect((await response).status()).toBe(409)
  await expect(page.getByText('提成规则阶梯起点必须严格递增：项目业绩', { exact: true })).toBeVisible()
  await expect(dialog).toBeVisible()
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  const list = await api<Schema['CommissionSchemeVersionList']>(token, 'list_commission_scheme_versions', { limit: 1 })
  expect(list.versions[0]!.version).toBe(version.version)
})

test('店长只看业绩规则，看不到提成方案', async ({ page }) => {
  await loginRole(page, '店长', '/settings/commission')
  await expect(page.locator('[data-setting=performance_split]')).toBeVisible()
  await expect(page.getByTestId('scheme-detail')).toHaveCount(0)
  await expect(page.getByRole('button', { name: '修改方案' })).toHaveCount(0)
})

test('提成版本迟到的旧详情不覆盖当前版本', async ({ page }) => {
  const { version: a } = await seed('21.00')
  const { version: b } = await seed('32.00')
  await loginOwner(page, '/settings/commission')
  await expect(page.getByTestId('scheme-detail')).toBeVisible()
  const gate = await holdOp(page, 'get_commission_scheme', { match: body => body.version === a.version })
  await openVersions(page)
  await page.getByRole('button', { name: `版本 ${a.version}`, exact: true }).click()
  await gate.ready
  await page.getByRole('button', { name: `版本 ${b.version}`, exact: true }).click()
  await expect(page.getByTestId('scheme-detail')).toContainText('32%')
  await releaseStale(page, 'get_commission_scheme', gate, body => body.version === a.version)
  await expect(page.getByTestId('scheme-detail')).toContainText(`版本 ${b.version}`)
  await expect(page.getByTestId('scheme-detail')).toContainText('32%')
  await expect(page.getByTestId('scheme-detail')).not.toContainText('21%')
})

test('历史岗位和离职员工在编辑后保留', async ({ page }) => {
  const { token, version } = await seed()
  const suffix = uniqueSuffix()
  const position = await createPosition(token, `历史岗位${suffix}`)
  const staff = await createStaff(token, `离职员工${suffix}`, suffix)
  const scheme: Schema['CommissionScheme'] = {
    rules: [{ source: 'item', base: 'paid', by_position: true, by_designated: true, by_member: true, cells: [{ position_id: position.id, designated: true, member: false, percent: '13.00' }] }],
    overrides: [], excluded_staff: [staff.id]
  }
  const old = await api<View>(token, 'save_commission_scheme', { effective_from: version.effective_from, scheme })
  await api(token, 'update_position', { ...position, active: false })
  await api(token, 'deactivate_staff', { staff_id: staff.id })
  await loginOwner(page)
  // 某岗位已不在选项里时，编辑仍使用版本视图带回的名称和格子。
  await page.route('**/api/ops/list_positions', async (route) => {
    const response = await route.fetch()
    const data = await response.json() as Schema['PositionList']
    await route.fulfill({ response, json: { items: data.items.filter(p => p.id !== position.id) } })
  })
  await page.goto('/settings/commission')
  await openVersions(page)
  await page.getByRole('button', { name: `版本 ${old.version}`, exact: true }).click()
  const detail = page.getByTestId('scheme-detail')
  await expectTexts(detail, position.name, '指定', '散客')
  const dialog = await openEditor(page)
  const cell = dialog.locator(`[data-position="${position.id}"]`).filter({ has: page.getByLabel('比例', { exact: true }) })
  await expect(cell).toHaveAttribute('aria-label', `${position.name}，指定，散客`)
  await expect(cell.getByLabel('比例', { exact: true })).toHaveValue('13.00')
  await expect(dialog.getByRole('combobox', { name: '不计提成的员工', exact: true })).toContainText(`${staff.name}（离职）`)
  const next = await saved(page)
  expect(inputScheme(await api<View>(token, 'get_commission_scheme', { version: next.version }))).toEqual(scheme)
})

test('提成方案加载中的自动选择不覆盖手动选择', async ({ page }) => {
  const { version: clicked } = await seed('21.00')
  await seed('32.00')
  await loginOwner(page)
  const gate = await holdOp(page, 'get_commission_scheme', { match: body => Boolean(body.date) })
  await page.goto('/settings/commission')
  await gate.ready
  await page.getByRole('button', { name: `版本 ${clicked.version}`, exact: true }).click()
  const detail = page.getByTestId('scheme-detail')
  await expect(detail).toContainText('21%')
  await releaseStale(page, 'get_commission_scheme', gate, body => !!body.date)
  await expectTexts(detail, `版本 ${clicked.version}`, '21%')
})

test('关闭来源规则时移除该来源的覆盖比例', async ({ page }) => {
  const { token, version } = await seed()
  const suffix = uniqueSuffix()
  const staff = await createStaff(token, `覆盖员工${suffix}`, suffix)
  const scheme = inputScheme(version)
  scheme.rules.push({ source: 'consume', base: 'performance', by_position: false, by_designated: false, by_member: false, cells: [{ percent: '10.00' }] })
  scheme.overrides.push({ source: 'consume', staff_id: staff.id, percent: '20.00' })
  await api(token, 'save_commission_scheme', { effective_from: version.effective_from, scheme })
  await loginOwner(page, '/settings/commission')
  const dialog = await openEditor(page)
  await expect(dialog.getByTestId('override-row')).toContainText('耗卡业绩')
  await dialog.getByRole('switch', { name: '按耗卡业绩计提成', exact: true }).click()
  const next = await saved(page)
  const actual = inputScheme(await api<View>(token, 'get_commission_scheme', { version: next.version }))
  expect(actual.rules.some(r => r.source === 'consume')).toBe(false)
  expect(actual.overrides.some(o => o.source === 'consume')).toBe(false)
  expect(actual.rules).toEqual(inputScheme(version).rules)
})
