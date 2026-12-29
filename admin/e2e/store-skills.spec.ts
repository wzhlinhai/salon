import { expect, test, type Page } from '@playwright/test'
import { loginOwner, loginRole } from './fixtures/ui'

// 门店 SOP：员工写的等老板批准，老板写的直接生效；只有老板能批准、驳回、停用。

const row = (page: Page, section: 'pending' | 'approved' | 'archived', title: string) =>
  page.getByTestId(`skills-${section}`).locator('[data-skill-proposal]').filter({ hasText: title })

async function write(page: Page, item: { title: string, summary?: string, body: string }) {
  await page.getByTestId('skill-input-title').fill(item.title)
  if (item.summary) await page.getByTestId('skill-input-summary').fill(item.summary)
  await page.getByTestId('skill-input-body').fill(item.body)
  await page.getByTestId('skill-propose-submit').click()
}

test('发型师写 SOP 要等老板批准，正文带手机号会被拦下，自己写的能撤回', async ({ page }) => {
  const title = `烫前发质评估 ${Date.now().toString(36)}`
  await loginRole(page, '发型师', '/settings/ai-skills')
  await expect(page.getByRole('heading', { name: '门店 SOP' })).toBeVisible()

  // 没填的写在那一格下面；手机号由后端拦下，弹窗不关。
  await page.getByTestId('skill-propose-open').click()
  await page.getByTestId('skill-propose-submit').click()
  await expect(page.getByText('请填写名称，不超过 80 字')).toBeVisible()
  await write(page, { title, summary: '烫发前', body: '受损发质软化前先打 13800138000 联系店长。' })
  await expect(page.getByTestId('skill-propose-error')).toContainText('手机号')
  await page.getByTestId('skill-input-body').fill('先检查发尾弹性，极度受损先做蛋白打底再上软化。')
  await page.getByTestId('skill-propose-submit').click()
  await expect(page.getByText('已提交，等老板批准', { exact: true })).toBeVisible()

  const pending = row(page, 'pending', title)
  await pending.getByTestId('skill-toggle').click()
  await expect(pending.getByTestId('skill-body')).toContainText('蛋白打底')
  // 红线：非老板绝不可见批准或驳回按钮。
  await expect(pending.getByTestId('skill-approve-btn')).toHaveCount(0)
  await expect(pending.getByTestId('skill-reject-btn')).toHaveCount(0)
  await pending.getByTestId('skill-withdraw-btn').click()
  await page.getByTestId('skill-withdraw-confirm').click()
  await expect(page.getByText('已撤回', { exact: true })).toBeVisible()
  await expect(pending).toHaveCount(0)
  await expect(row(page, 'approved', title)).toHaveCount(0)
  await page.getByTestId('skills-archived-toggle').click()
  await expect(row(page, 'archived', title)).toContainText('已撤回')
})

test('老板批准、驳回；员工改的批准后替代旧版；停用后不再使用', async ({ page }) => {
  const suffix = Date.now().toString(36)
  const approveTitle = `染后护色指引 ${suffix}`
  const rejectTitle = `试行定金方案 ${suffix}`
  const revisedTitle = `染后护色新版 ${suffix}`

  await loginRole(page, '发型师', '/settings/ai-skills')
  for (const item of [
    { title: approveTitle, summary: '染发后', body: '染后 48 小时内使用护色洗发水并避免高温夹板。' },
    { title: rejectTitle, summary: '周末预约', body: '周末烫染预约统一先收 100 元定金。' }
  ]) {
    await page.getByTestId('skill-propose-open').click()
    await write(page, item)
    await expect(row(page, 'pending', item.title)).toBeVisible()
  }

  await loginOwner(page, '/settings/ai-skills')
  const pending = row(page, 'pending', approveTitle)
  await pending.getByTestId('skill-toggle').click()
  await pending.getByTestId('skill-approve-btn').click()
  await expect(page.getByText('已批准', { exact: true })).toBeVisible()
  await expect(pending).toHaveCount(0)
  const active = row(page, 'approved', approveTitle)
  await expect(active).toBeVisible()

  const rejected = row(page, 'pending', rejectTitle)
  await rejected.getByTestId('skill-toggle').click()
  await rejected.getByTestId('skill-reject-btn').click()
  await page.getByTestId('skill-reject-confirm').click()
  await expect(page.getByText('请填写理由，不超过 200 字')).toBeVisible()
  await page.getByTestId('skill-reject-reason').fill('本季度暂不收定金')
  await page.getByTestId('skill-reject-confirm').click()
  await expect(page.getByText('已驳回', { exact: true })).toBeVisible()
  await expect(rejected).toHaveCount(0)
  await expect(row(page, 'approved', rejectTitle)).toHaveCount(0)
  await page.getByTestId('skills-archived-toggle').click()
  const archived = row(page, 'archived', rejectTitle)
  await expect(archived).toContainText('已驳回')
  await archived.getByTestId('skill-toggle').click()
  await expect(archived.getByTestId('skill-review-reason')).toContainText('本季度暂不收定金')

  // 发型师没有停用，但可以改：表单带出原内容，批准前旧版仍在用。
  await loginRole(page, '发型师', '/settings/ai-skills')
  await active.getByTestId('skill-toggle').click()
  await expect(active.getByTestId('skill-disable-btn')).toHaveCount(0)
  await active.getByTestId('skill-revise-btn').click()
  await expect(page.getByTestId('skill-input-title')).toHaveValue(approveTitle)
  await expect(page.getByTestId('skill-input-summary')).toHaveValue('染发后')
  await write(page, { title: revisedTitle, body: '染后 72 小时内使用护色洗发水。' })
  const revision = row(page, 'pending', revisedTitle)
  await expect(revision).toBeVisible()
  await expect(active).toBeVisible()

  await loginOwner(page, '/settings/ai-skills')
  await revision.getByTestId('skill-toggle').click()
  await expect(revision.getByTestId('skill-replaces')).toContainText(approveTitle)
  await revision.getByTestId('skill-approve-btn').click()
  const revised = row(page, 'approved', revisedTitle)
  await expect(revised).toBeVisible()
  await expect(active).toHaveCount(0)

  await revised.getByTestId('skill-toggle').click()
  await revised.getByTestId('skill-disable-btn').click()
  await page.getByTestId('skill-disable-confirm').click()
  await expect(page.getByText('已停用', { exact: true })).toBeVisible()
  await expect(revised).toHaveCount(0)
  await page.getByTestId('skills-archived-toggle').click()
  await expect(row(page, 'archived', revisedTitle)).toContainText('已停用')
})

test('老板自己写的不用再批，保存后直接使用；修改同样当场替代', async ({ page }) => {
  const title = `烫后回访 ${Date.now().toString(36)}`
  await loginOwner(page, '/settings/ai-skills')
  await page.getByTestId('skill-propose-open').click()
  await write(page, { title, summary: '烫发离店后第三天', body: '上午发消息问卷度。' })
  await expect(page.getByText('已生效', { exact: true })).toBeVisible()
  const active = row(page, 'approved', title)
  await active.getByTestId('skill-toggle').click()
  await active.getByTestId('skill-revise-btn').click()
  await write(page, { title, body: '上午打电话问卷度。' })
  await expect(page.getByTestId('skill-propose-submit')).toHaveCount(0)
  await expect(active).toHaveCount(1)
  await active.getByTestId('skill-toggle').click()
  await expect(active.getByTestId('skill-body')).toHaveText('上午打电话问卷度。')
})
