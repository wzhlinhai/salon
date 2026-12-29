import { expect, test } from '@playwright/test'
import { loginOwner, loginRole } from './fixtures/ui'

// 门店 SOP 技能建议卡完整闭环：
// 1. 非老板（发型师）可查看、提议（含隐私拦截校验）、撤回自己的待审建议，但绝对看不到批准/驳回入口；
// 2. 老板可看到待审批列表并执行批准生效与驳回，结果立即分层落入「已生效 SOP」或「历史记录」；
// 3. 发型师提议修改已生效的 SOP，老板批准后替代旧版，再停用，停用后离开「已生效 SOP」。

test('发型师无审批入口，可提议 SOP（含手机号拦截）并撤回自己的待审建议', async ({ page }) => {
  const suffix = Date.now().toString(36)
  const title = `烫前发质评估 ${suffix}`

  await loginRole(page, '发型师', '/settings/ai-skills')
  await expect(page.getByRole('heading', { name: '门店 SOP' })).toBeVisible()

  // 打开提议弹窗：填写含手机号的正文会被后端拦截并停留在弹窗内。
  await page.getByTestId('skill-propose-open').click()
  await page.getByTestId('skill-input-title').fill(title)
  await page.getByTestId('skill-input-summary').fill('烫发前检查受损度并决定软化时长')
  await page.getByTestId('skill-input-body').fill('受损发质软化前先打 13800138000 联系店长。')
  await page.getByTestId('skill-propose-submit').click()
  await expect(page.getByTestId('skill-propose-error')).toContainText('手机号')

  // 改为通用门店做法后提交成功，进入「待老板审批」列表。
  await page.getByTestId('skill-input-body').fill('烫发前先检查发尾弹性，极度受损先做蛋白打底再上软化。')
  await page.getByTestId('skill-propose-submit').click()
  await expect(page.getByText('已提交待老板审批', { exact: true })).toBeVisible()

  const pendingRow = page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: title })
  await expect(pendingRow).toBeVisible()
  await expect(pendingRow).toContainText(title)
  await expect(pendingRow.getByTestId('skill-pending-hint')).toHaveText('待老板审批后生效')
  // 红线：非老板绝不可见批准或驳回按钮。
  await expect(pendingRow.getByTestId('skill-approve-btn')).toHaveCount(0)
  await expect(pendingRow.getByTestId('skill-reject-btn')).toHaveCount(0)
  // 提议人本人可以撤回待审建议。
  await pendingRow.getByTestId('skill-withdraw-btn').click()
  await page.getByTestId('skill-withdraw-confirm').click()
  await expect(page.getByText('已撤回', { exact: true })).toBeVisible()
  await expect(page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: title })).toHaveCount(0)

  // 展开「历史记录」能看到该条已撤回记录，且不在「已生效 SOP」里。
  await expect(page.getByTestId('skills-approved').locator('[data-skill-proposal]').filter({ hasText: title })).toHaveCount(0)
  await page.getByTestId('skills-archived-toggle').click()
  await expect(page.getByTestId('skills-archived').locator('[data-skill-proposal]').filter({ hasText: title })).toContainText('已撤回')
})

test('老板批准进入已生效 SOP，驳回进入历史记录；修改替代旧版，停用后不再生效', async ({ page }) => {
  const suffix = Date.now().toString(36)
  const approveTitle = `染后护色指引 ${suffix}`
  const rejectTitle = `试行定金方案 ${suffix}`

  // 先由发型师提交两条建议卡（一条待批，一条待驳回）。
  await loginRole(page, '发型师', '/settings/ai-skills')
  for (const item of [
    { title: approveTitle, summary: '染发后洗护提醒', body: '染后 48 小时内使用护色洗发水并避免高温夹板。' },
    { title: rejectTitle, summary: '周末预约收定金', body: '周末烫染预约统一先收 100 元定金。' }
  ]) {
    await page.getByTestId('skill-propose-open').click()
    await page.getByTestId('skill-input-title').fill(item.title)
    await page.getByTestId('skill-input-summary').fill(item.summary)
    await page.getByTestId('skill-input-body').fill(item.body)
    await page.getByTestId('skill-propose-submit').click()
    await expect(page.getByText('已提交待老板审批', { exact: true })).toBeVisible()
  }

  // 老板登录审批。
  await loginOwner(page, '/settings/ai-skills')
  const approveRow = page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: approveTitle })
  await expect(approveRow).toBeVisible()
  await approveRow.getByTestId('skill-approve-btn').click()
  await page.getByTestId('skill-approve-reason').fill('全店按此执行')
  await page.getByTestId('skill-approve-confirm').click()
  await expect(page.getByText('已批准生效', { exact: true })).toBeVisible()

  // 批准后立即离开待审批，进入「已生效 SOP」。
  await expect(page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: approveTitle })).toHaveCount(0)
  const activeRow = page.getByTestId('skills-approved').locator('[data-skill-proposal]').filter({ hasText: approveTitle })
  await expect(activeRow).toBeVisible()
  await activeRow.locator('summary').click()
  await expect(activeRow).toContainText('护色洗发水')
  await expect(activeRow).toContainText('全店按此执行')

  // 驳回另一条建议卡。
  const rejectRow = page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: rejectTitle })
  await expect(rejectRow).toBeVisible()
  await rejectRow.getByTestId('skill-reject-btn').click()
  await page.getByTestId('skill-reject-reason').fill('本季度暂不收定金')
  await page.getByTestId('skill-reject-confirm').click()
  await expect(page.getByText('已驳回', { exact: true })).toBeVisible()

  await expect(page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: rejectTitle })).toHaveCount(0)
  await expect(page.getByTestId('skills-approved').locator('[data-skill-proposal]').filter({ hasText: rejectTitle })).toHaveCount(0)
  await page.getByTestId('skills-archived-toggle').click()
  const archivedRow = page.getByTestId('skills-archived').locator('[data-skill-proposal]').filter({ hasText: rejectTitle })
  await expect(archivedRow).toContainText('已驳回')
  await archivedRow.locator('summary').click()
  await expect(archivedRow.getByTestId('skill-review-reason')).toContainText('本季度暂不收定金')

  // 发型师没有停用入口，但可以提议修改：表单带出原内容，批准前旧版仍生效。
  const revisedTitle = `染后护色新版 ${suffix}`
  await loginRole(page, '发型师', '/settings/ai-skills')
  await activeRow.locator('summary').click()
  await expect(activeRow.getByTestId('skill-disable-btn')).toHaveCount(0)
  await activeRow.getByTestId('skill-revise-btn').click()
  await expect(page.getByTestId('skill-input-title')).toHaveValue(approveTitle)
  await page.getByTestId('skill-input-title').fill(revisedTitle)
  await page.getByTestId('skill-input-body').fill('染后 72 小时内使用护色洗发水。')
  await page.getByTestId('skill-propose-submit').click()
  await expect(page.getByText('已提交待老板审批', { exact: true })).toBeVisible()
  await expect(activeRow).toBeVisible()

  // 老板批准修改：旧版离开「已生效 SOP」，新版接替。
  await loginOwner(page, '/settings/ai-skills')
  const revisedPending = page.getByTestId('skills-pending').locator('[data-skill-proposal]').filter({ hasText: revisedTitle })
  await expect(revisedPending.getByTestId('skill-replaces')).toContainText(approveTitle)
  await revisedPending.getByTestId('skill-approve-btn').click()
  await page.getByTestId('skill-approve-confirm').click()
  await expect(page.getByText('已批准生效', { exact: true })).toBeVisible()
  const revisedRow = page.getByTestId('skills-approved').locator('[data-skill-proposal]').filter({ hasText: revisedTitle })
  await expect(revisedRow).toBeVisible()
  await expect(activeRow).toHaveCount(0)

  // 老板停用：离开「已生效 SOP」，在历史记录里标为已停用。
  await revisedRow.locator('summary').click()
  await revisedRow.getByTestId('skill-disable-btn').click()
  await page.getByTestId('skill-disable-confirm').click()
  await expect(page.getByText('已停用', { exact: true })).toBeVisible()
  await expect(revisedRow).toHaveCount(0)
  await page.getByTestId('skills-archived-toggle').click()
  await expect(page.getByTestId('skills-archived').locator('[data-skill-proposal]').filter({ hasText: revisedTitle })).toContainText('已停用')
})
