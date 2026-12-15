import { expect, test, type Page } from '@playwright/test'
import { api, apiLogin, customerAction, hire, login, owner, uniquePhone, uniqueSuffix } from './helpers'

async function search(page: Page, query: string) {
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_overview') && r.request().postDataJSON().query === query)
  await page.getByLabel('搜索顾客', { exact: true }).fill(query)
  await page.getByLabel('搜索顾客', { exact: true }).press('Enter')
  return (await response).json()
}

async function create(page: Page, name: string, number: string) {
  await page.getByRole('button', { name: '新建顾客', exact: true }).click()
  const form = page.getByRole('dialog', { name: '新顾客', exact: true })
  await form.getByLabel('手机号', { exact: true }).fill(number)
  await form.getByLabel('称呼', { exact: true }).fill(name)
  await form.getByRole('button', { name: '仅建档', exact: true }).click()
  await expect(page.getByTestId('customer-profile')).toBeVisible()
}

async function select(page: Page, label: string, name: string) {
  await page.getByLabel(label, { exact: true }).click()
  await page.getByRole('option', { name, exact: true }).click()
}

test('前台重复手机号打开同一位顾客，不再新建', async ({ page }) => {
  const receptionist = await hire('前台')
  const number = uniquePhone()
  const name = `前台顾客${Date.now()}`
  await login(page, receptionist.account, receptionist.password)
  await page.goto('/customers')
  await create(page, name, number)
  const firstURL = page.url()
  await page.goto('/customers')
  await create(page, '重复建档', number)
  await expect(page.getByText('这个手机号已有档案', { exact: true })).toBeVisible()
  await expect(page).toHaveURL(firstURL)
  await expect(page.getByTestId('customer-profile')).toContainText(name)
})

test('只看自己负责顾客的员工新建顾客后能打开档案、直接开单，别人的号码不跳转', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const role = await api<{ id: string }>(token, 'create_role', {
    name: `只看自己${suffix}`,
    permissions: [{ permission: 'customer.view', scope: 'self' }, { permission: 'customer.edit' }, { permission: 'order.create' }]
  })
  const staff = await api<{ id: string, name: string }>(token, 'create_staff', { name: `只看自己${suffix}`, number: suffix, role_ids: [role.id] })
  const account = `scoped-${suffix}`
  const password = `password-${suffix}`
  await api(token, 'set_staff_login', { staff_id: staff.id, login_account: account, password })
  const others = uniquePhone()
  await api(token, 'create_customer', { name: `别人的顾客${suffix}`, phone: others })
  await login(page, account, password)

  // 顾客页「新建顾客」→「只建档」：建完就是自己负责的，档案打得开。
  await page.goto('/customers')
  await create(page, `自己建的${suffix}`, uniquePhone())
  await expect(page.getByTestId('customer-profile').getByRole('heading', { name: `自己建的${suffix}`, exact: true })).toBeVisible()
  await expect(page.getByTestId('customer-profile')).toContainText(`负责人 ${staff.name}`)

  // Ctrl K「用这个号新建」→ 回车「建好，开单」：开单弹窗带着这位顾客。
  const fresh = uniquePhone()
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI').fill(fresh)
  await dialog.getByRole('option', { name: `用 ${fresh.slice(0, 3)} ${fresh.slice(3, 7)} ${fresh.slice(7)} 新建顾客` }).click()
  const form = page.getByRole('dialog', { name: '新顾客' })
  await form.getByLabel('称呼', { exact: true }).fill(`搜索建的${suffix}`)
  await form.getByLabel('称呼', { exact: true }).press('Enter')
  await expect(page).toHaveURL(/\/cashier/)
  await expect(page.getByRole('dialog', { name: '开单' })).toContainText(`搜索建的${suffix}`)
  await page.getByRole('dialog', { name: '开单' }).getByRole('button', { name: '取消', exact: true }).click()

  // 号码已有档案但不归自己负责（老板建的、没设负责人）：说清楚看不到，弹窗留着，不跳转、不新建。
  await page.goto('/customers')
  await page.getByRole('button', { name: '新建顾客', exact: true }).click()
  const again = page.getByRole('dialog', { name: '新顾客', exact: true })
  await again.getByLabel('手机号', { exact: true }).fill(others)
  await again.getByLabel('称呼', { exact: true }).fill('重复建档')
  await again.getByRole('button', { name: '仅建档', exact: true }).click()
  await expect(page.getByText('这个手机号已有档案，但不在你能查看的范围内', { exact: true })).toBeVisible()
  await expect(again).toBeVisible()
  await expect(page).toHaveURL('/customers')
})

test('前台看到完整手机号，发型师看到打码号码', async ({ page }) => {
  const receptionist = await hire('前台')
  const stylist = await hire('发型师')
  const token = await apiLogin(receptionist.account, receptionist.password)
  const number = uniquePhone()
  const name = `手机号顾客${Date.now()}`
  const { customer } = await api(token, 'create_customer', { name, phone: number })
  await login(page, receptionist.account, receptionist.password)
  await page.goto('/customers')
  await search(page, name)
  await expect(page.getByTestId('customer-row').filter({ hasText: name })).toContainText(number)
  await page.goto(`/customers/${customer.id}`)
  await expect(page.getByTestId('customer-profile')).toContainText(number)
  await login(page, stylist.account, stylist.password)
  await page.goto('/customers')
  await search(page, name)
  const masked = `${number.slice(0, 3)}****${number.slice(-4)}`
  await expect(page.getByTestId('customer-row').filter({ hasText: name })).toContainText(masked)
  await expect(page.getByTestId('customer-row').filter({ hasText: name })).not.toContainText(number)
  await page.goto(`/customers/${customer.id}`)
  await expect(page.getByTestId('customer-profile')).toContainText(masked)
  await expect(page.getByTestId('customer-profile')).not.toContainText(number)
})

test('店长合并顾客时迁移安全标签，默认搜索隐藏被合并顾客', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  const keepName = `保留顾客${suffix}`
  const mergedName = `并入顾客${suffix}`
  const keep = (await api(token, 'create_customer', { name: keepName, phone: uniquePhone() })).customer
  const merged = (await api(token, 'create_customer', { name: mergedName, phone: uniquePhone() })).customer
  const { business_date } = await api(token, 'get_settings', {})
  await api(token, 'add_safety_label', { customer_id: merged.id, kind: 'allergy', source: 'customer_said', observed_on: business_date, note: `染发过敏${suffix}` })
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${keep.id}`)
  await customerAction(page, '合并重复顾客')
  // 菜单收起后光标还在搜索框里：不被拿回「顾客操作」、再被弹窗拦到关闭钮上（不然接着按回车就把弹窗关了）。
  // 弹窗一开菜单就被标成对读屏隐藏，按角色找会提前找不到；这里等它真从页面上拿掉。
  await expect(page.locator('[role="menu"]')).toHaveCount(0)
  // 菜单卸载时 reka 用 setTimeout(0) 把焦点还给菜单按钮（DropdownMenuContent 的 handleCloseAutoFocus）；排在它后面再看焦点。
  await page.evaluate(() => new Promise(resolve => setTimeout(() => setTimeout(resolve))))
  await expect(page.getByLabel('搜索另一位顾客', { exact: true })).toBeFocused()
  await page.getByLabel('搜索另一位顾客', { exact: true }).fill(mergedName)
  await page.getByLabel('搜索另一位顾客', { exact: true }).press('Enter')
  await page.getByRole('button', { name: new RegExp(mergedName) }).click()
  await expect(page.getByRole('button', { name: '保留这位顾客' })).toHaveCount(2)
  await page.getByRole('button', { name: '保留这位顾客' }).first().click()
  await page.getByRole('button', { name: '继续合并', exact: true }).click()
  await expect(page.getByText('合并后不能撤销，被合并顾客的安全标签等记录都归到保留的顾客名下。', { exact: true })).toBeVisible()
  await page.getByRole('dialog', { name: '合并这两位顾客？', exact: true }).getByRole('button', { name: '合并', exact: true }).click()
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByText(`染发过敏${suffix}`, { exact: true })).toBeVisible()
  await expect(detail.getByTestId('customer-labels').getByText('过敏', { exact: true })).toBeVisible()
  await expect(page).toHaveURL(new RegExp(`/customers/${keep.id}$`))
  await page.goto('/customers')
  expect((await search(page, mergedName)).items).toEqual([])
  await expect(page.getByRole('button', { name: mergedName, exact: true })).toHaveCount(0)
  // 已合并的顾客不再去读卡和红包（后端按不存在回 404），页面不弹错。
  const notFound: string[] = []
  page.on('response', (r) => {
    if (r.url().includes('/api/ops/') && r.status() === 404) notFound.push(r.url())
  })
  await page.goto(`/customers/${merged.id}`)
  await expect(page.getByText('已合并到另一位顾客', { exact: true })).toBeVisible()
  await expect(page.getByTestId('customer-cards')).toHaveCount(0)
  await expect(page.getByTestId('customer-last')).toHaveCount(0)
  await expect(page.getByTestId('customer-earlier')).toHaveCount(0)
  // 等请求都回来再看，免得 404 还在路上就判过了。
  await page.waitForLoadState('networkidle')
  expect(notFound).toEqual([])
  await expect(page.getByRole('button', { name: '修改资料', exact: true })).toHaveCount(0)
  await page.getByRole('link', { name: '查看保留的顾客', exact: true }).click()
  await expect(detail.getByRole('heading', { name: keepName, exact: true })).toBeVisible()
})

test('店长从空查询分页找到全空未识别顾客，并选择保留另一位有手机号的顾客', { tag: '@store-customer-dataset' }, async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const name = `识别顾客${Date.now()}`
  const keep = (await api(token, 'create_customer', { name, phone: uniquePhone() })).customer
  const blank = (await api(token, 'create_customer', {})).customer
  expect(blank.name).toBeNull()
  expect(blank.phone).toBeNull()
  expect(blank.gender).toBeNull()
  expect(blank.source).toBeNull()
  expect(blank.note).toBeNull()
  const newerIDs: string[] = []
  for (let i = 0; i < 50; i++) {
    const { customer } = await api(token, 'create_customer', {})
    newerIDs.unshift(customer.id)
  }
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${keep.id}`)
  await customerAction(page, '合并重复顾客')
  const mergeDialog = page.getByRole('dialog', { name: '合并重复顾客', exact: true })
  await expect(mergeDialog.getByLabel('搜索另一位顾客', { exact: true })).toHaveValue('')
  await expect(mergeDialog.locator('[data-customer-id]')).toHaveCount(50)
  expect(await mergeDialog.locator('[data-customer-id]').evaluateAll(rows => rows.map(r => r.getAttribute('data-customer-id')))).toEqual(newerIDs)
  await mergeDialog.getByRole('button', { name: '下一页', exact: true }).click()
  await expect(mergeDialog.getByText('第 2 页', { exact: true })).toBeVisible()
  await expect(mergeDialog.locator(`[data-customer-id="${keep.id}"]`)).toHaveCount(0)
  await mergeDialog.locator(`[data-customer-id="${blank.id}"]`).click()
  await expect(mergeDialog.getByRole('button', { name: '保留这位顾客', exact: true })).toHaveCount(2)
  await mergeDialog.getByRole('button', { name: '上一页', exact: true }).click()
  await expect(mergeDialog.locator('[data-customer-id]')).toHaveCount(50)
  await page.goto(`/customers/${blank.id}`)
  await customerAction(page, '合并重复顾客')
  await expect(mergeDialog.locator('[data-customer-id]')).toHaveCount(50)
  await mergeDialog.getByRole('button', { name: '下一页', exact: true }).click()
  await expect(mergeDialog.locator(`[data-customer-id="${blank.id}"]`)).toHaveCount(0)
  await mergeDialog.locator(`[data-customer-id="${keep.id}"]`).click()
  await mergeDialog.getByRole('button', { name: '保留这位顾客', exact: true }).nth(1).click()
  await mergeDialog.getByRole('button', { name: '继续合并', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '合并这两位顾客？', exact: true })).toContainText(`保留${name}被合并未识别顾客`)
  await page.getByRole('dialog', { name: '合并这两位顾客？', exact: true }).getByRole('button', { name: '合并', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/customers/${keep.id}$`))
  await expect(page.getByTestId('customer-profile').getByRole('heading', { name, exact: true })).toBeVisible()
  expect((await api(token, 'get_customer', { id: blank.id })).merged_into).toBe(keep.id)
})

test('店长把停用员工负责的顾客交接后，按新负责人筛选可见', async ({ page }) => {
  const manager = await hire('店长')
  const from = await hire('发型师')
  const to = await hire('发型师')
  const token = await apiLogin(owner.account, owner.password)
  const { staff: fromMe } = await api(await apiLogin(from.account, from.password), 'get_me', {})
  const { staff: toMe } = await api(await apiLogin(to.account, to.password), 'get_me', {})
  const suffix = Date.now()
  const names = [`交接甲${suffix}`, `交接乙${suffix}`]
  const a = (await api(token, 'create_customer', { name: names[0], phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: names[1], phone: uniquePhone() })).customer
  await api(token, 'assign_customer_responsible', { customer_ids: [a.id, b.id], staff_id: fromMe.id })
  await api(token, 'deactivate_staff', { staff_id: fromMe.id })
  await login(page, manager.account, manager.password)
  await page.goto('/customers')
  await page.getByRole('button', { name: '更多操作', exact: true }).click()
  await page.getByRole('menuitem', { name: '负责人交接', exact: true }).click()
  await select(page, '原负责人', `${fromMe.name}（已停用）`)
  await select(page, '新负责人', toMe.name)
  await page.getByRole('button', { name: '交接', exact: true }).click()
  await expect(page.getByText('已移交 2 位顾客', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '筛选', exact: true }).click()
  await page.getByRole('menuitem', { name: '负责人', exact: true }).click()
  await page.getByRole('menuitemcheckbox', { name: toMe.name, exact: true }).click()
  await expect(page.getByTestId('filter-chip')).toHaveText(`负责人 是${toMe.name}`)
  await expect(page.getByTestId('customer-row')).toHaveCount(2)
  await expect(page.getByTestId('segment-all').getByTestId('segment-count')).toHaveText('2')
  await expect(page.getByTestId('customer-list')).toContainText(names[0]!)
  await expect(page.getByTestId('customer-list')).toContainText(names[1]!)
  const narrowed = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_overview') && !r.request().postDataJSON().responsible_staff_id)
  await page.getByRole('button', { name: '清除负责人筛选', exact: true }).click()
  await narrowed
  await expect(page.getByTestId('filter-chip')).toHaveCount(0)
  await page.getByRole('button', { name: '筛选', exact: true }).click()
  await page.getByRole('menuitem', { name: '负责人', exact: true }).click()
  await page.getByRole('menuitemcheckbox', { name: toMe.name, exact: true }).click()
  await expect(page.getByTestId('customer-row')).toHaveCount(2)
  await page.getByRole('button', { name: names[0]!, exact: true }).click()
  await page.getByTestId('customer-profile').getByRole('button', { name: '修改记录', exact: true }).click()
  const log = page.getByTestId('customer-log-entry').filter({ has: page.getByText('负责人交接', { exact: true }) })
  await expect(log).toHaveCount(1)
  await expect(log.getByTestId('log-change')).toHaveCount(1)
  await expect(log.getByTestId('log-change')).toContainText('负责人')
  await expect(log.getByTestId('log-before')).toHaveText(fromMe.name)
  await expect(log.getByTestId('log-after')).toHaveText(toMe.name)
})

test('点分组只列这一组的顾客，没有已结订单的新建顾客只在全部里', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const name = `分组顾客${Date.now()}`
  await api(token, 'create_customer', { name, phone: uniquePhone() })
  await login(page, owner.account, owner.password)
  await page.goto('/customers')
  await search(page, name)
  const row = page.getByTestId('customer-row').filter({ hasText: name })
  await expect(row).toContainText('暂无已结订单')
  await expect(page.getByTestId('segment-all')).toHaveAttribute('aria-pressed', 'true')
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_overview') && r.request().postDataJSON().segment === 'sleeping')
  await page.getByTestId('segment-sleeping').click()
  expect((await (await response).json()).items).toEqual([])
  await expect(page.getByTestId('segment-sleeping')).toHaveAttribute('aria-pressed', 'true')
  await expect(row).toHaveCount(0)
  await expect(page.getByText('没有找到顾客', { exact: true })).toBeVisible()
  await page.getByTestId('segment-all').click()
  await expect(row).toHaveCount(1)
})

test('翻到第二页后切分组、改排序都从第一页开始', async ({ page }) => {
  const offsets: number[] = []
  const sorts: string[] = []
  await page.route('**/api/ops/list_customer_overview', async (route) => {
    offsets.push(route.request().postDataJSON().offset ?? 0)
    sorts.push(route.request().postDataJSON().sort)
    // 只把总数放大到三页，翻页和切分组走真实接口。切分组、改排序会取消上一条请求，
    // 被取消的请求读不到响应，直接放弃，不算失败。
    try {
      const response = await route.fetch()
      const body = await response.json()
      await route.fulfill({ response, json: { ...body, total: 120 } })
    } catch {
      // 请求已被页面取消
    }
  })
  await login(page, owner.account, owner.password)
  await page.goto('/customers')
  await expect(page.getByText('第 1 页，共 3 页', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '下一页', exact: true }).click()
  await expect(page.getByText('第 2 页，共 3 页', { exact: true })).toBeVisible()
  expect(offsets.at(-1)).toBe(50)
  await page.getByTestId('segment-due').click()
  await expect(page.getByTestId('segment-due')).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByText('第 1 页，共 3 页', { exact: true })).toBeVisible()
  expect(offsets.at(-1)).toBe(0)
  // 该回来了默认按晚了几天排，不出排序小签
  expect(sorts.at(-1)).toBe('overdue')
  await expect(page.getByTestId('sort-chip')).toHaveCount(0)
  await page.getByRole('button', { name: '下一页', exact: true }).click()
  await expect(page.getByText('第 2 页，共 3 页', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '更多操作', exact: true }).click()
  await page.getByRole('menuitemcheckbox', { name: '按累计消费', exact: true }).click()
  await expect(page.getByText('第 1 页，共 3 页', { exact: true })).toBeVisible()
  expect(offsets.at(-1)).toBe(0)
  await expect(page.getByTestId('sort-chip')).toHaveText('排序累计消费')
  await page.getByRole('button', { name: '恢复默认排序', exact: true }).click()
  await expect(page.getByTestId('sort-chip')).toHaveCount(0)
  await expect.poll(() => sorts.at(-1)).toBe('overdue')
})

test('发型师没有合并重复顾客和负责人交接入口', async ({ page }) => {
  const stylist = await hire('发型师')
  const token = await apiLogin(stylist.account, stylist.password)
  const { customer } = await api(token, 'create_customer', { name: `权限顾客${Date.now()}`, phone: uniquePhone() })
  await login(page, stylist.account, stylist.password)
  await page.goto('/customers')
  await expect(page.getByRole('heading', { name: '顾客', exact: true })).toBeVisible()
  // ··· 里人人有排序，负责人交接只给能分配负责人的人
  await page.getByRole('button', { name: '更多操作', exact: true }).click()
  await expect(page.getByRole('menuitemcheckbox', { name: '按上次结账', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '负责人交接', exact: true })).toHaveCount(0)
  await page.keyboard.press('Escape')
  await search(page, customer.name)
  await expect(page.getByTestId('customer-row').filter({ hasText: customer.name })).toHaveCount(1)
  await expect(page.getByTestId('customer-list').getByRole('checkbox')).toHaveCount(0)
  await page.goto(`/customers/${customer.id}`)
  await expect(page.getByRole('button', { name: '修改资料', exact: true })).toBeVisible()
  // 发型师有安全标签权限，菜单一定在；里面不能有合并
  await page.getByRole('button', { name: '顾客操作', exact: true }).click()
  await expect(page.getByRole('menuitem', { name: '添加安全标签', exact: true })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '合并重复顾客', exact: true })).toHaveCount(0)
})

test('修改顾客资料保留已有字段，补改手机号及安全标签可操作并留下日志', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  const name = `资料顾客${suffix}`
  const { customer } = await api(token, 'create_customer', { name, gender: 'female', note: `原备注${suffix}` })
  const number = uniquePhone()
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${customer.id}`)
  await page.getByRole('button', { name: '修改资料', exact: true }).click()
  const form = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await form.getByLabel('姓名', { exact: true }).fill(`${name}改`)
  await form.getByRole('button', { name: '保存', exact: true }).click()
  const detail = page.getByTestId('customer-profile')
  await expect(detail).toContainText(`原备注${suffix}`)
  await expect(detail).toContainText('女')
  await customerAction(page, '添加手机号')
  await page.getByRole('dialog', { name: '添加手机号', exact: true }).getByLabel('手机号', { exact: true }).fill(number)
  await page.getByRole('dialog', { name: '添加手机号', exact: true }).getByRole('button', { name: '保存', exact: true }).click()
  await expect(detail).toContainText(number)
  await customerAction(page, '修改手机号')
  const newNumber = uniquePhone()
  await page.getByRole('dialog', { name: '修改手机号', exact: true }).getByLabel('手机号', { exact: true }).fill(newNumber)
  await page.getByRole('dialog', { name: '修改手机号', exact: true }).getByRole('button', { name: '保存', exact: true }).click()
  await expect(detail).toContainText(newNumber)
  await customerAction(page, '添加安全标签')
  const labelForm = page.getByRole('dialog', { name: '添加安全标签', exact: true })
  await labelForm.getByLabel('备注', { exact: true }).fill(`观察备注${suffix}`)
  await labelForm.getByRole('button', { name: '保存', exact: true }).click()
  await expect(detail.getByText(`观察备注${suffix}`, { exact: true })).toBeVisible()
  await detail.getByRole('button', { name: /^撤销/ }).click()
  await page.getByRole('dialog', { name: /^撤销「.+」标签？$/ }).getByRole('button', { name: '撤销', exact: true }).click()
  await expect(detail.getByTestId('customer-labels')).toHaveCount(0)
  await detail.getByRole('button', { name: '修改记录', exact: true }).click()
  await expect(page.getByTestId('customer-logs')).toContainText('撤销安全标签')
  const saved = await api(token, 'get_customer', { id: customer.id })
  expect(saved.name).toBe(`${name}改`)
  expect(saved.gender).toBe('female')
  expect(saved.note).toBe(`原备注${suffix}`)
  expect(saved.phone).toBe(newNumber)
  expect(saved.active_safety_labels).toEqual([])
})

test('店长多选分配负责人，可清空负责人', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const { staff } = await api(token, 'get_me', {})
  const prefix = `分配顾客${Date.now()}`
  const a = (await api(token, 'create_customer', { name: `${prefix}甲`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `${prefix}乙`, phone: uniquePhone() })).customer
  await login(page, manager.account, manager.password)
  await page.goto('/customers')
  await search(page, prefix)
  // 勾了才浮出批量栏，Esc 取消选择
  await page.getByRole('checkbox', { name: `选择顾客 ${prefix}甲`, exact: true }).check()
  await expect(page.getByTestId('bulk-bar')).toContainText('选了 1 位')
  await page.keyboard.press('Escape')
  await expect(page.getByTestId('bulk-bar')).toHaveCount(0)
  await page.getByRole('checkbox', { name: `选择顾客 ${prefix}甲`, exact: true }).check()
  await page.getByRole('checkbox', { name: `选择顾客 ${prefix}乙`, exact: true }).check()
  await page.getByTestId('bulk-bar').getByRole('button', { name: '更换负责人', exact: true }).click()
  await select(page, '负责人', staff.name)
  await page.getByRole('dialog', { name: '更换负责人', exact: true }).getByRole('button', { name: '确认', exact: true }).click()
  await expect(page.getByTestId('customer-row').filter({ hasText: staff.name })).toHaveCount(2)
  await page.getByRole('checkbox', { name: `选择顾客 ${prefix}甲`, exact: true }).check()
  await page.getByRole('checkbox', { name: `选择顾客 ${prefix}乙`, exact: true }).check()
  await page.getByTestId('bulk-bar').getByRole('button', { name: '更换负责人', exact: true }).click()
  await page.getByRole('dialog', { name: '更换负责人', exact: true }).getByRole('button', { name: '确认', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '更换负责人', exact: true })).toHaveCount(0)
  await expect(page.getByTestId('bulk-bar')).toHaveCount(0)
  expect((await api(token, 'get_customer', { id: a.id })).responsible).toBeNull()
  expect((await api(token, 'get_customer', { id: b.id })).responsible).toBeNull()
})

test('老板管理顾客来源，发型师只读且新建时不列停用来源', async ({ page }) => {
  const stylist = await hire('发型师')
  const name = `来源${Date.now()}`
  await login(page, owner.account, owner.password)
  await page.goto('/settings/sources')
  const card = page.locator('[data-setting=customer_sources]')
  await card.getByLabel('新顾客来源', { exact: true }).fill(name)
  await card.getByRole('button', { name: '添加', exact: true }).click()
  const row = card.locator('div.flex').filter({ has: page.getByRole('textbox', { name: `顾客来源 ${name}`, exact: true }) })
  const deactivated = page.waitForResponse(r => r.url().endsWith('/api/ops/update_customer_source'))
  await row.getByRole('switch').uncheck()
  await expect(row.getByRole('switch')).not.toBeChecked()
  expect((await deactivated).ok()).toBe(true)
  await login(page, stylist.account, stylist.password)
  await page.goto('/settings/sources')
  await expect(card).toContainText(name)
  await expect(card.getByRole('textbox')).toHaveCount(0)
  await expect(card.getByRole('switch')).toHaveCount(0)
  await expect(card.getByRole('button', { name: '添加', exact: true })).toHaveCount(0)
  await page.goto('/customers')
  await page.getByRole('button', { name: '新建顾客', exact: true }).click()
  const sources = page.getByRole('dialog', { name: '新顾客', exact: true }).getByRole('group', { name: '来源' })
  await expect(sources.getByRole('button').first()).toBeVisible()
  await expect(sources.getByRole('button', { name, exact: true })).toHaveCount(0)
})

test('切换顾客后丢弃迟到的详情，编辑仍预填当前顾客', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  const a = (await api(token, 'create_customer', { name: `竞态甲${suffix}`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `竞态乙${suffix}`, phone: uniquePhone() })).customer
  let releaseA!: () => void
  const blocked = new Promise<void>((resolve) => {
    releaseA = resolve
  })
  let startedA!: () => void
  const started = new Promise<void>((resolve) => {
    startedA = resolve
  })
  await page.route('**/api/ops/get_customer', async (route) => {
    if (route.request().postDataJSON().id === a.id) {
      startedA()
      await blocked
    }
    await route.continue()
  })
  await page.route('**/api/ops/list_audit_log', async (route) => {
    if (route.request().postDataJSON().target_id === a.id) {
      await blocked
    }
    await route.continue()
  })
  await login(page, manager.account, manager.password)
  const startedLog = page.waitForRequest(r => r.url().endsWith('/api/ops/list_audit_log') && r.postDataJSON().target_id === a.id)
  // 修改记录开着侧滑才读，带 ?tab=logs 打开，迟到的日志和详情一起被挡住。
  await page.goto(`/customers/${a.id}?tab=logs`)
  await Promise.all([started, startedLog])
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}?tab=logs`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, b.id)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.locator('h1')).toHaveText(b.name)
  const lateResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/get_customer') && r.request().postDataJSON().id === a.id)
  const lateLogResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/list_audit_log') && r.request().postDataJSON().target_id === a.id)
  releaseA()
  await Promise.all([lateResponse, lateLogResponse].map(async response => (await response).finished()))
  // eslint-disable-next-line no-restricted-syntax -- 旧详情被丢弃后没有可观察的状态变化，响应接收完成也不能确认组件回调已执行。
  await page.waitForTimeout(500)
  await expect(detail).toContainText(b.name)
  await expect(detail).not.toContainText(a.name)
  await expect(page.getByRole('dialog', { name: '修改记录', exact: true })).not.toContainText(a.name)
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: '修改资料', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '修改顾客资料', exact: true }).getByLabel('姓名', { exact: true })).toHaveValue(b.name)
})

test('切回同一顾客后丢弃旧详情，编辑预填最新姓名', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = Date.now()
  const a = (await api(token, 'create_customer', { name: `回切甲${suffix}`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `回切乙${suffix}`, phone: uniquePhone() })).customer
  let releaseA!: () => void
  const blocked = new Promise<void>((resolve) => {
    releaseA = resolve
  })
  let startedA!: () => void
  const started = new Promise<void>((resolve) => {
    startedA = resolve
  })
  let firstA = true
  await page.route('**/api/ops/get_customer', async (route) => {
    if (route.request().postDataJSON().id === a.id && firstA) {
      firstA = false
      const response = await route.fetch()
      startedA()
      await blocked
      await route.fulfill({ response })
    } else {
      await route.continue()
    }
  })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${a.id}`)
  await started
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, b.id)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, a.id)
  await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  const form = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  const newName = `${a.name}新姓名`
  await form.getByLabel('姓名', { exact: true }).fill(newName)
  await form.getByRole('button', { name: '保存', exact: true }).click()
  await expect(form).toHaveCount(0)
  await expect(detail.getByRole('heading', { name: newName, exact: true })).toBeVisible()
  const lateResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/get_customer') && r.request().postDataJSON().id === a.id)
  releaseA()
  await (await lateResponse).finished()
  // eslint-disable-next-line no-restricted-syntax -- 旧详情被丢弃后没有可观察的状态变化，响应接收完成也不能确认组件回调已执行。
  await page.waitForTimeout(500)
  await expect(detail.getByRole('heading', { name: newName, exact: true })).toBeVisible()
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  await expect(form.getByLabel('姓名', { exact: true })).toHaveValue(newName)
})

test('切换顾客后迟到的资料保存不关闭当前编辑弹窗或提示成功', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  const a = (await api(token, 'create_customer', { name: `保存竞态甲${suffix}`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `保存竞态乙${suffix}`, phone: uniquePhone() })).customer
  let releaseA!: () => void
  const blocked = new Promise<void>((resolve) => {
    releaseA = resolve
  })
  let startedA!: () => void
  const started = new Promise<void>((resolve) => {
    startedA = resolve
  })
  await page.route('**/api/ops/update_customer_profile', async (route) => {
    if (route.request().postDataJSON().id === a.id) {
      startedA()
      await blocked
    }
    await route.continue()
  })
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${a.id}`)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  const form = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await form.getByLabel('姓名', { exact: true }).fill(`${a.name}改`)
  await form.getByRole('button', { name: '保存', exact: true }).click()
  await started
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, b.id)
  await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  await expect(form.getByLabel('姓名', { exact: true })).toHaveValue(b.name)
  const save = form.getByRole('button', { name: '保存', exact: true })
  await expect(save).toBeEnabled()
  const lateResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/update_customer_profile') && r.request().postDataJSON().id === a.id)
  releaseA()
  const response = await lateResponse
  await response.finished()
  expect(response.ok()).toBe(true)
  await expect(save).toBeEnabled()
  await expect(form).toBeVisible()
  await expect(form.getByLabel('姓名', { exact: true })).toHaveValue(b.name)
  await expect(page).toHaveURL(new RegExp(`/customers/${b.id}$`))
  await expect(page.getByText('资料已保存', { exact: true })).toHaveCount(0)
  expect((await api(token, 'get_customer', { id: a.id })).name).toBe(`${a.name}改`)
})

test('切换顾客后迟到的合并不跳转详情或提示成功', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  const a = (await api(token, 'create_customer', { name: `合并竞态甲${suffix}`, phone: uniquePhone() })).customer
  const c = (await api(token, 'create_customer', { name: `合并竞态丙${suffix}`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `合并竞态乙${suffix}`, phone: uniquePhone() })).customer
  let releaseA!: () => void
  const blocked = new Promise<void>((resolve) => {
    releaseA = resolve
  })
  let startedA!: () => void
  const started = new Promise<void>((resolve) => {
    startedA = resolve
  })
  await page.route('**/api/ops/merge_customers', async (route) => {
    if (route.request().postDataJSON().keep_id === a.id) {
      startedA()
      await blocked
    }
    await route.continue()
  })
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${a.id}`)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
  await customerAction(page, '合并重复顾客')
  const mergeDialog = page.getByRole('dialog', { name: '合并重复顾客', exact: true })
  await mergeDialog.getByLabel('搜索另一位顾客', { exact: true }).fill(c.name)
  await mergeDialog.getByLabel('搜索另一位顾客', { exact: true }).press('Enter')
  await mergeDialog.locator(`[data-customer-id="${c.id}"]`).click()
  await mergeDialog.getByRole('button', { name: '继续合并', exact: true }).click()
  await page.getByRole('dialog', { name: '合并这两位顾客？', exact: true }).getByRole('button', { name: '合并', exact: true }).click()
  await started
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, b.id)
  await expect(detail.getByRole('heading', { name: b.name, exact: true })).toBeVisible()
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  const form = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await expect(form.getByLabel('姓名', { exact: true })).toHaveValue(b.name)
  const save = form.getByRole('button', { name: '保存', exact: true })
  await expect(save).toBeEnabled()
  const lateResponse = page.waitForResponse(r => r.url().endsWith('/api/ops/merge_customers') && r.request().postDataJSON().keep_id === a.id)
  releaseA()
  const response = await lateResponse
  await response.finished()
  expect(response.ok()).toBe(true)
  await expect(save).toBeEnabled()
  await expect(page).toHaveURL(new RegExp(`/customers/${b.id}$`))
  await expect(form).toBeVisible()
  await expect(form.getByLabel('姓名', { exact: true })).toHaveValue(b.name)
  await expect(page.getByText('顾客已合并', { exact: true })).toHaveCount(0)
  expect((await api(token, 'get_customer', { id: c.id })).merged_into).toBe(a.id)
})

test('顾客日志按游标加载更多，不重不漏', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `日志分页${Date.now()}`, phone: uniquePhone() })
  for (let i = 0; i < 51; i++) {
    await api(token, 'update_customer_profile', { id: customer.id, note: `分页记录${i}` })
  }
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}?tab=logs`)
  const detail = page.getByRole('dialog', { name: '修改记录', exact: true })
  const rows = detail.getByTestId('customer-log-entry')
  await expect(rows).toHaveCount(50)
  const more = detail.getByRole('button', { name: '加载更多', exact: true })
  await expect(more).toBeVisible()
  await more.click()
  await expect(rows).toHaveCount(52)
  await expect(more).toHaveCount(0)
  const created = rows.filter({ hasText: '新建顾客' })
  await expect(created).toHaveCount(1)
  await expect(created.getByTestId('log-change')).toHaveCount(2)
  await expect(created).toContainText(customer.name)
  await expect(created).not.toContainText('未填写')
  const latest = rows.first()
  await expect(latest.getByTestId('log-change')).toHaveCount(1)
  await expect(latest.getByTestId('log-before')).toHaveText('分页记录49')
  await expect(latest.getByTestId('log-after')).toHaveText('分页记录50')
})

test('资料保存但没改动时日志写明没有变化', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `日志无变化${Date.now()}`, phone: uniquePhone() })
  await api(token, 'update_customer_profile', { id: customer.id, name: customer.name, note: '同一条备注' })
  await api(token, 'update_customer_profile', { id: customer.id, name: customer.name, note: '同一条备注' })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}?tab=logs`)
  const detail = page.getByRole('dialog', { name: '修改记录', exact: true })
  const rows = detail.getByTestId('customer-log-entry')
  await expect(rows).toHaveCount(3)
  await expect(rows.first().getByTestId('log-change')).toHaveCount(0)
  await expect(rows.first()).toContainText('资料没有变化')
  await expect(rows.nth(1).getByTestId('log-after')).toHaveText('同一条备注')
})

test('顾客日志加载更多断网后可重试', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `日志重试${Date.now()}`, phone: uniquePhone() })
  for (let i = 0; i < 50; i++) {
    await api(token, 'update_customer_profile', { id: customer.id, note: `重试记录${i}` })
  }
  let abortMore = true
  await page.route('**/api/ops/list_audit_log', async (route) => {
    if (route.request().postDataJSON().before_id && abortMore) {
      abortMore = false
      await route.abort()
    } else {
      await route.continue()
    }
  })
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}?tab=logs`)
  const detail = page.getByRole('dialog', { name: '修改记录', exact: true })
  const rows = detail.getByTestId('customer-log-entry')
  await expect(rows).toHaveCount(50)
  const more = detail.getByRole('button', { name: '加载更多', exact: true })
  await more.click()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(more).toBeEnabled()
  await expect(rows).toHaveCount(50)
  await more.click()
  await expect(rows).toHaveCount(51)
  await expect(more).toHaveCount(0)
  expect(pageErrors).toEqual([])
})

test('切换顾客后丢弃迟到的加载更多日志', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const a = (await api(token, 'create_customer', { name: `日志竞态甲${Date.now()}`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `日志竞态乙${Date.now()}`, phone: uniquePhone() })).customer
  for (let i = 0; i < 50; i++) {
    await api(token, 'update_customer_profile', { id: a.id, note: `旧顾客${i}` })
  }
  let release!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  let started!: () => void
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/list_audit_log', async (route) => {
    const body = route.request().postDataJSON()
    if (body.target_id === a.id && body.before_id) {
      started()
      await blocked
    }
    await route.continue()
  })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${a.id}?tab=logs`)
  const detail = page.getByRole('dialog', { name: '修改记录', exact: true })
  await detail.getByRole('button', { name: '加载更多', exact: true }).click()
  await pending
  await page.evaluate((id) => {
    window.history.pushState({}, '', `/customers/${id}?tab=logs`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, b.id)
  await expect(page.getByTestId('customer-profile').locator('h1')).toHaveText(b.name)
  await expect(detail.getByTestId('customer-log-entry')).toHaveCount(1)
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/list_audit_log') && r.request().postDataJSON().before_id)
  release()
  await (await response).finished()
  // eslint-disable-next-line no-restricted-syntax -- 当前顾客没有加载更多按钮，旧请求结束也不会改变其 loading 状态，无法观察回调完成。
  await page.waitForTimeout(500)
  await expect(detail.getByTestId('customer-log-entry')).toHaveCount(1)
  await expect(detail.getByTestId('customer-logs')).not.toContainText(a.name)
  await expect(detail.getByRole('button', { name: '加载更多', exact: true })).toHaveCount(0)
})

test('顾客列表断网后结束加载并可重新搜索', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const name = `列表重试${Date.now()}`
  await api(token, 'create_customer', { name, phone: uniquePhone() })
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await login(page, owner.account, owner.password)
  await page.goto('/customers')
  await search(page, name)
  await expect(page.getByRole('button', { name, exact: true })).toBeVisible()
  await expect(page.getByTestId('customer-list')).toHaveAttribute('aria-busy', 'false')
  let abortSearch = true
  await page.route('**/api/ops/list_customer_overview', async (route) => {
    if (abortSearch) {
      abortSearch = false
      await route.abort()
    } else {
      await route.continue()
    }
  })
  await page.getByLabel('搜索顾客', { exact: true }).press('Enter')
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0)
  await expect(page.getByTestId('customer-list')).toHaveAttribute('aria-busy', 'false')
  await expect(page.getByLabel('搜索顾客', { exact: true })).toBeEnabled()
  await search(page, name)
  await expect(page.getByRole('button', { name, exact: true })).toBeVisible()
  expect(pageErrors).toEqual([])
})

test('合并搜索断网后结束搜索并可重试', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `合并重试${Date.now()}`, phone: uniquePhone() })
  const candidate = (await api(token, 'create_customer', { name: `重试候选${Date.now()}`, phone: uniquePhone() })).customer
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByRole('heading', { name: customer.name, exact: true })).toBeVisible()
  let abortSearch = true
  await page.route('**/api/ops/search_customers', async (route) => {
    if (abortSearch) {
      abortSearch = false
      await route.abort()
    } else {
      await route.continue()
    }
  })
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await customerAction(page, '合并重复顾客')
  const dialog = page.getByRole('dialog', { name: '合并重复顾客', exact: true })
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(dialog.locator('.animate-spin')).toHaveCount(0)
  await expect(dialog.getByText('没找到别的顾客', { exact: true })).toBeVisible()
  const input = dialog.getByLabel('搜索另一位顾客', { exact: true })
  await expect(input).toBeEnabled()
  await input.fill(candidate.name)
  await input.press('Enter')
  await expect(dialog.locator(`[data-customer-id="${candidate.id}"]`)).toBeVisible()
  expect(pageErrors).toEqual([])
})

for (const duringDebounce of [false, true]) {
  test(`搜索关键词变化${duringDebounce ? '防抖期间立即作废旧响应' : '后旧响应不覆盖第二次结果'}`, async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const suffix = Date.now()
    const a = (await api(token, 'create_customer', { name: `搜索甲${suffix}`, phone: uniquePhone() })).customer
    const b = (await api(token, 'create_customer', { name: `搜索乙${suffix}`, phone: uniquePhone() })).customer
    await login(page, owner.account, owner.password)
    await page.goto('/customers')
    await search(page, '没有这位顾客')
    await expect(page.getByTestId('customer-row')).toHaveCount(0)
    let release!: () => void
    const blocked = new Promise<void>((resolve) => {
      release = resolve
    })
    let started!: () => void
    const pending = new Promise<void>((resolve) => {
      started = resolve
    })
    await page.route('**/api/ops/list_customer_overview', async (route) => {
      if (route.request().postDataJSON().query === a.name) {
        const response = await route.fetch()
        started()
        await blocked
        await route.fulfill({ response })
      } else {
        await route.continue()
      }
    })
    const input = page.getByLabel('搜索顾客', { exact: true })
    await input.fill(a.name)
    await input.press('Enter')
    await pending
    if (duringDebounce) await page.clock.pauseAt(new Date())
    await input.fill(b.name)
    if (!duringDebounce) await expect(page.getByRole('button', { name: b.name, exact: true })).toBeVisible()
    const response = page.waitForResponse(r => r.url().endsWith('/api/ops/list_customer_overview') && r.request().postDataJSON().query === a.name)
    release()
    await (await response).finished()
    // eslint-disable-next-line no-restricted-syntax -- 丢弃旧搜索没有状态变化，等待页面处理旧响应；防抖期间冻结浏览器时钟以确保第二次请求尚未开始。
    await page.waitForTimeout(500)
    await expect(page.getByRole('button', { name: a.name, exact: true })).toHaveCount(0)
    if (duringDebounce) await page.clock.runFor(300)
    await expect(page.getByRole('button', { name: b.name, exact: true })).toBeVisible()
  })
}

for (const fails of [false, true]) {
  test(`切回同一顾客后旧保存${fails ? '失败仍提示错误' : '成功只落库'}且新窗口不关`, async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const a = (await api(token, 'create_customer', { name: `保存回切甲${Date.now()}`, phone: uniquePhone() })).customer
    const b = (await api(token, 'create_customer', { name: `保存回切乙${Date.now()}`, phone: uniquePhone() })).customer
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${a.id}`)
    const detail = page.getByTestId('customer-profile')
    await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
    let release!: () => void
    const blocked = new Promise<void>((resolve) => {
      release = resolve
    })
    let started!: () => void
    const pending = new Promise<void>((resolve) => {
      started = resolve
    })
    await page.route('**/api/ops/update_customer_profile', async (route) => {
      started()
      await blocked
      if (fails) await route.fulfill({ status: 409, json: { detail: '旧保存冲突' } })
      else await route.continue()
    })
    await detail.getByRole('button', { name: '修改资料', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
    await dialog.getByLabel('姓名', { exact: true }).fill(`${a.name}改`)
    await dialog.getByRole('button', { name: '保存', exact: true }).click()
    await pending
    for (const customer of [b, a]) {
      await page.evaluate((id) => {
        window.history.pushState({}, '', `/customers/${id}`)
        window.dispatchEvent(new PopStateEvent('popstate'))
      }, customer.id)
      await expect(detail.getByRole('heading', { name: customer.name, exact: true })).toBeVisible()
    }
    await detail.getByRole('button', { name: '修改资料', exact: true }).click()
    await expect(dialog.getByLabel('姓名', { exact: true })).toHaveValue(a.name)
    const response = page.waitForResponse(r => r.url().endsWith('/api/ops/update_customer_profile'))
    release()
    await (await response).finished()
    if (fails) await expect(page.getByText('旧保存冲突', { exact: true })).toBeVisible()
    else expect((await api(token, 'get_customer', { id: a.id })).name).toBe(`${a.name}改`)
    await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
    await expect(dialog).toBeVisible()
    await expect(dialog.getByLabel('姓名', { exact: true })).toHaveValue(a.name)
    await expect(page.getByText('资料已保存', { exact: true })).toHaveCount(0)
  })
}

for (const op of ['get_customer', 'list_audit_log', 'get_settings']) {
  test(`关闭顾客详情后丢弃迟到的${op}错误`, async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const { customer } = await api(token, 'create_customer', { name: `卸载顾客${Date.now()}`, phone: uniquePhone() })
    await login(page, owner.account, owner.password)
    let release!: () => void
    const blocked = new Promise<void>((resolve) => {
      release = resolve
    })
    let started!: () => void
    const pending = new Promise<void>((resolve) => {
      started = resolve
    })
    await page.route(`**/api/ops/${op}`, async (route) => {
      started()
      await blocked
      await route.fulfill({ status: 500, json: { detail: '迟到的详情错误' } })
    })
    // 修改记录开着侧滑才读；侧滑遮住面包屑，就在页面内跳回顾客列表。
    const logs = op === 'list_audit_log'
    await page.goto(`/customers/${customer.id}${logs ? '?tab=logs' : ''}`)
    await pending
    const detail = page.getByTestId('customer-profile')
    if (logs) {
      await page.evaluate(() => {
        window.history.pushState({}, '', '/customers')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
    } else await page.getByTestId('parent-crumb').click()
    await expect(detail).toHaveCount(0)
    const response = page.waitForResponse(r => r.url().endsWith(`/api/ops/${op}`))
    release()
    await (await response).finished()
    // eslint-disable-next-line no-restricted-syntax -- 组件已卸载，丢弃错误没有页面状态变化，等待迟到响应的回调执行。
    await page.waitForTimeout(500)
    expect(await page.getByText('迟到的详情错误', { exact: true }).count()).toBe(0)
  })
}

test('关闭顾客详情后旧保存成功不再加载详情或提示', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `卸载保存${Date.now()}`, phone: uniquePhone() })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  let release!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  let started!: () => void
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/update_customer_profile', async (route) => {
    started()
    await blocked
    await route.continue()
  })
  const dialog = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await dialog.getByLabel('姓名', { exact: true }).fill(`${customer.name}改`)
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await pending
  await dialog.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await page.getByTestId('parent-crumb').click()
  await expect(detail).toHaveCount(0)
  let callbacks = 0
  await page.route('**/api/ops/get_customer', async (route) => {
    callbacks++
    await route.continue()
  })
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/update_customer_profile'))
  release()
  await (await response).finished()
  // eslint-disable-next-line no-restricted-syntax -- 已卸载组件的 emit 无效，等待旧保存回调执行后检查没有后续详情加载或成功提示。
  await page.waitForTimeout(500)
  expect(callbacks).toBe(0)
  await expect(page.getByText('资料已保存', { exact: true })).toHaveCount(0)
  expect((await api(token, 'get_customer', { id: customer.id })).name).toBe(`${customer.name}改`)
})

test('切回同一顾客后旧保存断网仍提示错误且新窗口不关', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const a = (await api(token, 'create_customer', { name: `断网回切甲${Date.now()}`, phone: uniquePhone() })).customer
  const b = (await api(token, 'create_customer', { name: `断网回切乙${Date.now()}`, phone: uniquePhone() })).customer
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${a.id}`)
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByRole('heading', { name: a.name, exact: true })).toBeVisible()
  let release!: () => void
  const blocked = new Promise<void>((resolve) => {
    release = resolve
  })
  let started!: () => void
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  await page.route('**/api/ops/update_customer_profile', async (route) => {
    started()
    await blocked
    await route.abort()
  })
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await dialog.getByLabel('姓名', { exact: true }).fill(`${a.name}改`)
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await pending
  for (const customer of [b, a]) {
    await page.evaluate((id) => {
      window.history.pushState({}, '', `/customers/${id}`)
      window.dispatchEvent(new PopStateEvent('popstate'))
    }, customer.id)
    await expect(detail.getByRole('heading', { name: customer.name, exact: true })).toBeVisible()
  }
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  await expect(dialog.getByLabel('姓名', { exact: true })).toHaveValue(a.name)
  release()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(dialog.getByRole('button', { name: '保存', exact: true })).toBeEnabled()
  await expect(dialog).toBeVisible()
  await expect(dialog.getByLabel('姓名', { exact: true })).toHaveValue(a.name)
})

test('从列表点开整页档案：一句话写已结订单，修改记录从右侧滑出', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const name = `详情顾客${Date.now().toString(36)}`
  await api(token, 'create_customer', { name, phone: uniquePhone(), note: `详情备注${name}` })
  await login(page, owner.account, owner.password)
  await page.goto('/customers')
  await search(page, name)
  await page.getByTestId('customer-row').filter({ hasText: name }).click()
  const detail = page.getByTestId('customer-profile')
  await expect(detail.getByTestId('customer-rail')).toContainText(`详情备注${name}`)
  await expect(page).toHaveURL(/\/customers\/[0-9a-f-]+$/)
  await expect(detail.getByTestId('customer-summary')).toContainText('暂无已结订单')
  await expect(detail.getByTestId('customer-last')).toContainText('还没有服务记录')
  await detail.getByRole('button', { name: '修改记录', exact: true }).click()
  await expect(page.getByTestId('customer-logs')).toBeVisible()
  await expect(page).toHaveURL(/[?&]tab=logs/)
})

test('顾客档案只数已结订单：挂单不算，同日两单也不推断到店次数', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const suffix = uniqueSuffix()
  const number = uniquePhone()
  const { customer } = await api(token, 'create_customer', { name: `结单顾客${suffix}`, phone: number })
  const staff = await hire('发型师')
  const position = await api<{ id: string }>(token, 'create_position', { name: `结单岗位${suffix}` })
  const item = await api<{ id: string }>(token, 'create_item', {
    name: `结单项目${suffix}`, price: '88.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null,
    positions: [{ position_id: position.id, required: true }], level_prices: []
  })
  const open = () => api<{ id: string, net: string }>(token, 'open_order', {
    customer_id: customer.id, gender: 'female', designated: false,
    items: [{ item_id: item.id, staff: [{ slot: 1, staff_id: staff.id }] }]
  })
  const first = await open()
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const summary = page.getByTestId('customer-summary')
  await expect(summary).toContainText('暂无已结订单')
  const settle = (order: { id: string, net: string }) => api(token, 'checkout_orders', {
    orders: [{ order_id: order.id, payments: [{ method: 'cash', amount: order.net }] }]
  })
  await settle(first)
  await settle(await open())
  await page.reload()
  await expect(summary).toContainText('已结 2 单')
  await expect(summary).not.toContainText('平均间隔')
  await page.goto('/customers')
  await search(page, number)
  await expect(page.getByTestId('customer-row').filter({ hasText: number })).toContainText('已结 2 单')
  await page.keyboard.press('Control+k')
  const dialog = page.getByRole('dialog', { name: '搜索' })
  await dialog.getByPlaceholder('找顾客、员工、设置、页面，或说一句话交给 AI').fill(customer.name)
  await expect(dialog.getByRole('option').filter({ hasText: number })).toContainText('已结 2 单')
})

test.describe('手机顾客名册', () => {
  test.use({ hasTouch: true, viewport: { width: 390, height: 844 } })

  test('320 宽有长发型师名时，预约不挤掉顾客姓名', async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const name = `同名${uniqueSuffix().slice(-6)}`
    const { customer } = await api(token, 'create_customer', { name, phone: uniquePhone() })
    const staffName = '很长的发型师名字用来检查顾客名册的排版'
    await page.route('**/api/ops/list_customer_overview', async (route) => {
      const response = await route.fetch()
      const body = await response.json()
      for (const row of body.items) {
        if (row.customer.id === customer.id) {
          row.next_appointment = { starts_at: new Date().toISOString(), staff: { name: staffName } }
        }
      }
      await route.fulfill({ response, json: body })
    })
    await page.setViewportSize({ width: 320, height: 844 })
    await login(page, owner.account, owner.password)
    await page.goto('/customers')
    await search(page, name)
    const row = page.getByTestId('customer-row').filter({ hasText: name })
    const customerButton = row.getByRole('button', { name, exact: true })
    const appointment = row.getByText(staffName, { exact: false })
    await expect(customerButton).toBeInViewport()
    await expect(appointment).toBeVisible()
    const a = (await customerButton.boundingBox())!
    const b = (await appointment.boundingBox())!
    const r = (await row.boundingBox())!
    const nameLines = await customerButton.evaluate((button) => {
      const text = document.createRange()
      text.selectNodeContents(button)
      return text.getClientRects().length
    })
    expect(nameLines).toBe(1)
    expect(a.x + a.width).toBeLessThanOrEqual(b.x)
    expect(b.x + b.width).toBeLessThanOrEqual(r.x + r.width)
  })

  test('搜索栏聚焦不跳位，能按尾号区分同名顾客', async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const name = `同名${uniqueSuffix()}`
    const first = uniquePhone()
    const second = uniquePhone()
    await api(token, 'create_customer', { name, phone: first })
    const { customer } = await api(token, 'create_customer', { name, phone: second })
    await login(page, owner.account, owner.password)
    await page.goto('/customers')
    const input = page.getByLabel('搜索顾客', { exact: true })
    const filter = page.getByRole('button', { name: '筛选', exact: true })
    const more = page.getByRole('button', { name: '更多操作', exact: true })
    const create = page.getByRole('button', { name: '新建顾客', exact: true })
    const all = page.getByTestId('segment-all')
    await expect(all.getByTestId('segment-count')).not.toBeEmpty()
    await page.evaluate(() => document.fonts.ready)

    for (const width of [320, 375, 390]) {
      await page.setViewportSize({ width, height: 844 })
      await input.blur()
      const before = await input.boundingBox()
      await input.tap()
      expect(await input.boundingBox()).toEqual(before)
      expect(before!.y + before!.height).toBeLessThanOrEqual((await all.boundingBox())!.y)
      for (const action of [filter, more, create]) {
        await expect(action).toBeInViewport({ ratio: 1 })
        const box = (await action.boundingBox())!
        expect(Math.min(box.width, box.height)).toBeGreaterThanOrEqual(44)
      }
      // 只查文档宽度会漏掉面板内部的横向滚动。
      const overflow = await page.getByTestId('main-panel').evaluate(panel =>
        [panel, ...panel.querySelectorAll('*')].some(el => /auto|scroll/.test(getComputedStyle(el).overflowX) && el.scrollWidth > el.clientWidth + 1)
      )
      expect(overflow).toBe(false)
    }
    for (const next of [filter, more, create, all]) {
      await page.keyboard.press('Tab')
      await expect(next).toBeFocused()
    }
    await search(page, name)
    const total = page.getByTestId('customer-total')
    await expect(total).toHaveText('2 位')
    await expect(page.getByTestId('customer-row')).toHaveCount(2)
    await page.getByTestId('segment-sleeping').tap()
    await expect(total).toHaveText('0 位')
    await expect(input).toHaveValue(name)
    await all.tap()
    await expect(total).toHaveText('2 位')
    await search(page, second.slice(-4))
    const match = page.getByTestId('customer-row').filter({ hasText: name })
    await expect(match).toHaveCount(1)
    await expect(match.getByTestId('customer-phone')).toHaveText(second)
    await match.getByRole('button', { name, exact: true }).tap()
    await expect(page).toHaveURL(`/customers/${customer.id}`)
  })
})

test.describe('手机顾客档案', () => {
  test.use({ hasTouch: true })

  test('窄屏保留三字姓名和可点击的操作', async ({ page }) => {
    const token = await apiLogin(owner.account, owner.password)
    const { customer } = await api(token, 'create_customer', { name: '陈女士', phone: uniquePhone() })
    await login(page, owner.account, owner.password)
    await page.goto(`/customers/${customer.id}`)
    const profile = page.getByTestId('customer-profile')
    const heading = profile.getByRole('heading', { name: '陈女士', exact: true })
    const more = profile.getByRole('button', { name: '顾客操作', exact: true })
    for (const width of [375, 390]) {
      await page.setViewportSize({ width, height: 844 })
      await expect(heading).toBeVisible()
      await page.evaluate(() => document.fonts.ready)
      expect(await heading.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
      expect(await more.evaluate(el => el.getBoundingClientRect().height)).toBeGreaterThanOrEqual(44)
      await expect(profile.getByRole('link', { name: '开单', exact: true })).toBeInViewport()
      await more.tap()
      await expect(page.getByRole('menuitem', { name: '合并重复顾客' })).toBeVisible()
      await page.keyboard.press('Escape')
      await expect(page.getByRole('menu')).not.toBeVisible()
    }
  })
})

test('改资料时保留发质、喜好和忌讳', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `发质顾客${Date.now()}`, phone: uniquePhone() })
  await api(token, 'update_customer_profile', { id: customer.id, name: customer.name, hair_texture: '细软', preferences: '短发', dislikes: '烫发' })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const detail = page.getByTestId('customer-profile')
  await detail.getByRole('button', { name: '修改资料', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await dialog.getByLabel('姓名', { exact: true }).fill(`${customer.name}改`)
  const saved = page.waitForResponse(r => r.url().endsWith('/api/ops/update_customer_profile'))
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  expect((await saved).ok()).toBe(true)
  const after = await api(token, 'get_customer', { id: customer.id })
  expect([after.name, after.hair_texture, after.preferences, after.dislikes]).toEqual([`${customer.name}改`, '细软', '短发', '烫发'])
})

test('档案里就地改记住的事，只改这一条', async ({ page }) => {
  const token = await apiLogin(owner.account, owner.password)
  const { customer } = await api(token, 'create_customer', { name: `就地改${Date.now()}`, phone: uniquePhone(), note: '原备注' })
  await api(token, 'update_customer_profile', { id: customer.id, name: customer.name, note: '原备注', hair_texture: '细软' })
  await login(page, owner.account, owner.password)
  await page.goto(`/customers/${customer.id}`)
  const memory = page.getByTestId('customer-memory')
  await memory.getByRole('button', { name: /^编辑偏好：/ }).click()
  await memory.getByLabel('偏好', { exact: true }).fill('自然棕')
  await memory.getByRole('button', { name: '保存', exact: true }).click()
  await expect(memory.locator('[data-memory="preferences"]')).toContainText('自然棕')
  const after = await api(token, 'get_customer', { id: customer.id })
  expect([after.preferences, after.hair_texture, after.note, after.name]).toEqual(['自然棕', '细软', '原备注', customer.name])
})

test('修改资料里加别名，档案页显示「也叫」，按别名能搜到这位顾客（#618）', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  // 顾客列表只列有手机号的顾客。
  const { customer } = await api(token, 'create_customer', { name: `别名顾客${suffix}`, phone: uniquePhone() })
  const alias = `叫法${suffix}`
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${customer.id}`)
  await page.getByRole('button', { name: '修改资料', exact: true }).click()
  const form = page.getByRole('dialog', { name: '修改顾客资料', exact: true })
  await form.getByLabel('别名', { exact: true }).fill(alias)
  await form.getByLabel('别名', { exact: true }).press('Enter')
  await form.getByRole('button', { name: '保存', exact: true }).click()
  await expect(form).toBeHidden()
  await expect(page.getByTestId('customer-aliases')).toHaveText(`也叫 ${alias}`)
  expect((await api(token, 'get_customer', { id: customer.id })).aliases).toEqual([alias])

  await page.goto('/customers')
  expect((await search(page, alias)).items).toHaveLength(1)
  await expect(page.getByTestId('customer-row').filter({ hasText: customer.name })).toBeVisible()
})
