import { expect, test } from '@playwright/test'
import { env } from './env'
import { abortOnce, holdOp, loginOwner, loginRole } from './fixtures/ui'
import { api, apiLogin, hire, login } from './helpers'

// 见 app/plugins/e2e-hooks.client.ts
type E2EHooks = { __salonE2E: { getStore: () => Promise<unknown>, loadMe: () => Promise<{ staff: { id: unknown } } | null> } }

test('旧请求的 401 不会清除新登录凭证', async ({ page }) => {
  const employee = await hire('前台')
  const newToken = await apiLogin(employee.account, employee.password)
  await loginOwner(page)
  const gate = await holdOp(page, 'get_store', { reply: { status: 401, contentType: 'application/json', body: '{"detail":"unauthenticated"}' } })
  const oldRequest = page.evaluate(async () => {
    await (window as unknown as E2EHooks).__salonE2E.getStore()
  })
  await gate.ready
  await page.evaluate(token => localStorage.setItem('salon_token', token), newToken)
  gate.release()
  await oldRequest
  expect(await page.evaluate(() => localStorage.getItem('salon_token'))).toBe(newToken)
  await expect(page).not.toHaveURL(/\/login$/)
})

test('修改密码后清除登录状态并重新登录', async ({ page }) => {
  const employee = await loginRole(page, '前台')
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '修改密码' }).click()
  await page.getByLabel('原密码', { exact: true }).fill(employee.password)
  await page.getByLabel('新密码（至少 8 位）', { exact: true }).fill('new-e2e-password')
  await page.getByRole('button', { name: '修改密码', exact: true }).click()
  await expect(page).toHaveURL(/\/login$/)
  await expect(page.getByText('密码已修改，请重新登录', { exact: true })).toBeVisible()
  expect(await page.evaluate(() => localStorage.getItem('salon_token'))).toBeNull()
  await page.goto('/')
  await expect(page).toHaveURL(/\/login$/)
  await login(page, employee.account, 'new-e2e-password')
})

test('锁定账号的登录页显示后端 429 提示', async ({ page, request }) => {
  const employee = await hire('前台')
  for (let i = 0; i < 15; i++) {
    const response = await request.post(`${env.baseURL}/api/auth/login`, {
      data: { account: employee.account, password: 'wrong-password' }
    })
    expect(response.status()).toBe(401)
  }
  await page.goto('/login')
  await page.getByLabel('账号').fill(employee.account)
  await page.getByLabel('密码', { exact: true }).fill(employee.password)
  const response = page.waitForResponse(r => r.url().endsWith('/api/auth/login'))
  await page.getByRole('button', { name: '登录', exact: true }).click()
  expect((await response).status()).toBe(429)
  await expect(page.getByText('登录失败次数过多，请 15 分钟后再试', { exact: true })).toBeVisible()
})

test('账号密码没填时写在各自那一格，不发请求；密码可以看明文', async ({ page }) => {
  let sent = 0
  await page.route('**/api/auth/login', (route) => {
    sent++
    return route.abort()
  })
  await page.goto('/login')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect(page.getByText('请填写账号', { exact: true })).toBeVisible()
  await expect(page.getByText('请填写密码', { exact: true })).toBeVisible()
  await expect(page.getByLabel('账号')).toBeFocused()
  expect(sent).toBe(0)
  const password = page.getByLabel('密码', { exact: true })
  await password.fill('abc')
  await expect(password).toHaveAttribute('type', 'password')
  await page.getByRole('button', { name: '显示明文' }).click()
  await expect(password).toHaveAttribute('type', 'text')
})

test('登录断网后按钮恢复并可重新登录', async ({ page }) => {
  const employee = await hire('前台')
  await page.route('**/api/auth/login', route => route.abort(), { times: 1 })
  const pageErrors: string[] = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await page.goto('/login')
  await page.getByLabel('账号').fill(employee.account)
  await page.getByLabel('密码', { exact: true }).fill(employee.password)
  const button = page.getByRole('button', { name: '登录', exact: true })
  await button.click()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(button).toBeEnabled()
  await button.click()
  await expect(page.getByTestId('home-greeting')).toBeVisible()
  expect(pageErrors).toEqual([])
})

test('刷新时身份没读到，留在原页写明原因，重试后接着用', async ({ page }) => {
  await loginOwner(page, '/customers')
  let fail = true
  await page.route('**/api/ops/get_me', route => fail ? route.fulfill({ status: 502, body: '' }) : route.continue())
  await page.reload()
  const error = page.getByTestId('load-error').filter({ hasText: '页面加载失败' })
  await expect(error).toContainText('服务器出错，请稍后重试')
  await expect(page).toHaveURL(/\/customers$/)
  await error.getByRole('button', { name: '重试' }).click()
  await expect(error).toBeVisible()
  fail = false
  await error.getByRole('button', { name: '重试' }).click()
  await expect(error).toHaveCount(0)
  await expect(page.getByRole('heading', { name: '顾客', exact: true })).toBeVisible()
  await expect(page.getByTestId('personal-menu')).toBeVisible()
})

test('换账号后迟到的 get_me 不覆盖当前身份', async ({ page }) => {
  const employee = await hire('前台')
  const tokenB = await apiLogin(employee.account, employee.password)
  const identityB = await api(tokenB, 'get_me', {})
  await loginOwner(page)
  const gate = await holdOp(page, 'get_me', { once: true })
  // 页面没有重新读取身份的按钮，经 plugins/e2e-hooks.client.ts 直接调 useMe().load()；不刷新文档，保留在途 A 请求。
  const oldLoad = page.evaluate(() => (window as unknown as E2EHooks).__salonE2E.loadMe())
  await gate.ready
  await page.evaluate(async (token) => {
    localStorage.setItem('salon_token', token)
    await (window as unknown as E2EHooks).__salonE2E.loadMe()
  }, tokenB)
  await expect(page.getByTestId('personal-menu')).toContainText(identityB.staff.name)
  const response = page.waitForResponse(r => r.url().endsWith('/api/ops/get_me'))
  gate.release()
  await (await response).finished()
  expect((await oldLoad)?.staff.id).toBe(identityB.staff.id)
  await expect(page.getByTestId('personal-menu')).toContainText(identityB.staff.name)
})

test('修改密码断网后恢复并可重试', async ({ page }) => {
  const employee = await loginRole(page, '前台')
  await page.getByTestId('personal-menu').click()
  await page.getByRole('menuitem', { name: '修改密码' }).click()
  await page.getByLabel('原密码', { exact: true }).fill(employee.password)
  await page.getByLabel('新密码（至少 8 位）', { exact: true }).fill('retry-e2e-password')
  await abortOnce(page, 'change_my_password')
  const button = page.getByRole('button', { name: '修改密码', exact: true })
  await button.click()
  await expect(page.getByText('网络连接失败，请重试', { exact: true })).toBeVisible()
  await expect(button).toBeEnabled()
  await button.click()
  await expect(page).toHaveURL(/\/login$/)
})
