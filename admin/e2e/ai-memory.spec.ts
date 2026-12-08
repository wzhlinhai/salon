import { expect, test } from '@playwright/test'
import { api, apiLogin, hire, login, owner } from './helpers'

// 骨架第 4 步：老板写门店 AI 的规矩，员工写自己 AI 的规矩；AI 自己记下的只能看和删。

test('老板写门店的规矩，「我的」是另一套，重新打开还在', async ({ page }) => {
  const rule = `团购券先找核销的人 ${Date.now()}`
  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  await expect(page.getByTestId('memory-scope-store')).toHaveAttribute('aria-pressed', 'true')
  const input = page.getByTestId('memory-instructions-input')
  const save = page.getByTestId('memory-instructions-save')
  await expect(save).toBeDisabled()
  await input.fill(rule)
  await save.click()
  await expect(page.getByText('已保存，AI 下次做事就按这个来', { exact: true })).toBeVisible()
  await expect(save).toBeDisabled()

  await page.getByTestId('memory-scope-me').click()
  await expect(input).not.toHaveValue(rule)

  await page.reload()
  await expect(input).toHaveValue(rule)

  // 清掉，别的用例看到的门店 AI 不带这条规矩。
  const token = await apiLogin(owner.account, owner.password)
  await api(token, 'set_ai_instructions', { scope: 'store', content: '' })
})

test('发型师只看到自己的一套；写了手机号保存不了', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/ai-memory')
  await expect(page.getByTestId('memory-scope-store')).toHaveCount(0)
  const input = page.getByTestId('memory-instructions-input')
  await input.fill('有事打 13812345678')
  await page.getByTestId('memory-instructions-save').click()
  await expect(page.getByText('记忆里不写手机号，存顾客编号', { exact: true })).toBeVisible()

  await input.fill('提醒合成一条，早上别发')
  await page.getByTestId('memory-instructions-save').click()
  await expect(page.getByText('已保存，AI 下次做事就按这个来', { exact: true })).toBeVisible()
  await page.reload()
  await expect(input).toHaveValue('提醒合成一条，早上别发')
})

test('AI 自己记下的展开能看，记错的删掉', async ({ page }) => {
  const files = [
    { path: 'index.md', bytes: 40, updated_at: new Date().toISOString(), kind: '', source: 'chat', durable: true, title: '' },
    { path: 'notes/coupon_rules.md', bytes: 30, updated_at: new Date().toISOString(), kind: 'practice', source: 'auto', durable: true, title: '' },
    { path: 'progress/coupon-12ab.md', bytes: 30, updated_at: new Date().toISOString(), kind: 'progress', source: 'chat', durable: false, title: '团购券 12ab 等核销' },
    { path: 'reported.md', bytes: 20, updated_at: new Date().toISOString(), kind: '', source: 'chat', durable: true, title: '' }
  ]
  const deleted: string[] = []
  await page.route('**/api/ops/list_ai_memory', route => route.fulfill({ json: { files: files.filter(f => !deleted.includes(f.path)) } }))
  await page.route('**/api/ops/get_ai_memory_file', async (route) => {
    const { path } = route.request().postDataJSON() as { path: string }
    if (path === 'instructions.md') return route.fulfill({ json: { path, exists: false, content: '' } })
    return route.fulfill({ json: { path, exists: true, content: `${path} 的内容：店长说券先找核销的人` } })
  })
  await page.route('**/api/ops/delete_ai_memory_file', async (route) => {
    const { path } = route.request().postDataJSON() as { path: string }
    deleted.push(path)
    return route.fulfill({ json: { path } })
  })

  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  const list = page.getByTestId('memory-files')
  // index.md 是系统维护的目录，不列出来。
  await expect(list.locator('[data-memory-file]')).toHaveCount(3)
  await expect(list.locator('[data-memory-file="index.md"]')).toHaveCount(0)

  // 有标题的显示正文第一行，并写出种类、临时和谁记的。
  const progress = list.locator('[data-memory-file="progress/coupon-12ab.md"]')
  await expect(progress).toContainText('团购券 12ab 等核销')
  await expect(progress).toContainText('进行中的事')
  await expect(progress).toContainText('临时')
  await expect(progress).toContainText('AI 记的')
  // 进行中的事由 AI 维护：能删，不能改。
  await progress.getByText('团购券 12ab 等核销').click()
  await expect(progress.getByRole('button', { name: '删掉这条' })).toBeVisible()
  await expect(progress.getByRole('button', { name: '改这条' })).toHaveCount(0)

  const note = list.locator('[data-memory-file="notes/coupon_rules.md"]')
  await expect(note).toContainText('AI 自动记的')
  await note.getByText('笔记 · coupon rules').click()
  await expect(note.getByTestId('memory-file-content')).toContainText('店长说券先找核销的人')

  // 「已经告诉过的」只能看，不能删。
  const reported = list.locator('[data-memory-file="reported.md"]')
  await reported.getByText('已经告诉过的').click()
  await expect(reported.getByRole('button', { name: '删掉这条' })).toHaveCount(0)

  // 删一条时，输入框里没保存的字和别的已展开内容都留着。
  const input = page.getByTestId('memory-instructions-input')
  await input.fill('还没保存的规矩')
  await note.getByRole('button', { name: '删掉这条' }).click()
  await page.getByTestId('memory-delete-confirm').click()
  await expect(page.getByText('已删掉，AI 以后不会再按它来', { exact: true })).toBeVisible()
  expect(deleted).toEqual(['notes/coupon_rules.md'])
  await expect(list.locator('[data-memory-file]')).toHaveCount(2)
  await expect(input).toHaveValue('还没保存的规矩')
  await expect(reported.getByTestId('memory-file-content')).toContainText('店长说券先找核销的人')

  // 切到「我的」再切回来，门店那套没保存的字还在。
  await page.getByTestId('memory-scope-me').click()
  await expect(input).toHaveValue('')
  await page.getByTestId('memory-scope-store').click()
  await expect(input).toHaveValue('还没保存的规矩')
})

test('自己写一条笔记，展开能改，写了手机号存不了', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/ai-memory')
  const list = page.getByTestId('memory-files')

  await page.getByTestId('memory-note-new').click()
  await page.getByTestId('memory-note-content').fill('烫发前先问上次烫的时间\n间隔不到三个月的先提醒')
  await page.getByTestId('memory-note-save').click()
  await expect(page.getByText('已记下，AI 用得上时会看', { exact: true })).toBeVisible()

  const row = list.locator('[data-memory-file^="notes/manual-"]')
  await expect(row).toHaveCount(1)
  await expect(row).toContainText('烫发前先问上次烫的时间')
  await expect(row).toContainText('门店做法')
  await expect(row).toContainText('人写的')

  // 写了手机号保存不了，弹窗留着。
  await row.locator('summary').click()
  await row.getByRole('button', { name: '改这条' }).click()
  await page.getByTestId('memory-note-content').fill('烫发前先打 13812345678 问')
  await page.getByTestId('memory-note-save').click()
  await expect(page.getByText('记忆里不写手机号，存顾客编号', { exact: true })).toBeVisible()

  await page.getByTestId('memory-note-content').fill('烫发前先问上次烫的时间\n间隔不到两个月的先提醒')
  await page.getByTestId('memory-note-durable').click()
  await page.getByTestId('memory-note-save').click()
  await expect(page.getByText('已改好，AI 以后按改过的来', { exact: true })).toBeVisible()
  await expect(row.getByTestId('memory-file-content')).toContainText('间隔不到两个月')
  await expect(row).toContainText('临时')

  await page.reload()
  await expect(list.locator('[data-memory-file^="notes/manual-"]')).toHaveCount(1)
})

test('改过的笔记能看以前的样子并恢复，删掉的能找回', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/ai-memory')
  const list = page.getByTestId('memory-files')

  await page.getByTestId('memory-note-new').click()
  await page.getByTestId('memory-note-content').fill('染发前先做皮试\n第一版')
  await page.getByTestId('memory-note-save').click()
  await expect(page.getByText('已记下，AI 用得上时会看', { exact: true })).toBeVisible()
  const row = list.locator('[data-memory-file^="notes/manual-"]')
  await row.locator('summary').click()
  await row.getByRole('button', { name: '改这条' }).click()
  await page.getByTestId('memory-note-content').fill('染发前先做皮试\n第二版')
  await page.getByTestId('memory-note-save').click()
  await expect(row.getByTestId('memory-file-content')).toContainText('第二版')

  // 以前的样子：改之前的第一版留着，恢复后展开的内容换回第一版。
  await row.getByRole('button', { name: '以前的样子' }).click()
  const versions = page.getByTestId('memory-versions')
  await expect(versions.locator('[data-memory-version]')).toHaveCount(1)
  await expect(versions).toContainText(`${stylist.name}改了`)
  await versions.locator('summary').first().click()
  await expect(versions.getByTestId('memory-version-content')).toContainText('第一版')
  await versions.getByRole('button', { name: '恢复成这一版' }).click()
  await expect(page.getByText('已恢复成这一版，AI 以后按它来', { exact: true })).toBeVisible()
  await expect(row.getByTestId('memory-file-content')).toContainText('第一版')

  // 删掉后在「删掉的」里找回。
  await row.getByRole('button', { name: '删掉这条' }).click()
  await page.getByTestId('memory-delete-confirm').click()
  await expect(page.getByText('已删掉，AI 以后不会再按它来', { exact: true })).toBeVisible()
  await expect(list.locator('[data-memory-file^="notes/manual-"]')).toHaveCount(0)
  const deleted = page.getByTestId('memory-deleted')
  await deleted.locator('summary').click()
  await expect(deleted.locator('[data-memory-deleted^="notes/manual-"]')).toHaveCount(1)
  await expect(deleted.locator('[data-memory-deleted^="notes/manual-"]')).toContainText('染发前先做皮试')
  await deleted.getByRole('button', { name: '找回' }).click()
  await expect(versions).toContainText(`${stylist.name}删了`)
  await versions.locator('summary').first().click()
  await expect(versions.getByTestId('memory-version-content')).toContainText('第一版')
  await versions.getByRole('button', { name: '恢复成这一版' }).click()
  await expect(page.getByText('已恢复成这一版，AI 以后按它来', { exact: true })).toBeVisible()
  await expect(list.locator('[data-memory-file^="notes/manual-"]')).toHaveCount(1)
  await expect(deleted.locator('[data-memory-deleted]')).toHaveCount(0)
  await expect(deleted).toContainText('没有删掉的')

  // 找回那一次之前文件不存在：最新一条写「找回了删掉的文件」，没有内容也不能恢复成它。
  await row.locator('summary').click()
  await row.getByRole('button', { name: '以前的样子' }).click()
  const found = versions.locator('[data-memory-version]').first()
  await expect(found).toContainText(`${stylist.name}找回了删掉的文件`)
  await found.locator('summary').click()
  await expect(found).toContainText('没有可恢复的内容')
  await expect(found.getByRole('button', { name: '恢复成这一版' })).toHaveCount(0)
})

test('规矩改过后也能看以前的样子', async ({ page }) => {
  const stylist = await hire('发型师')
  await login(page, stylist.account, stylist.password)
  await page.goto('/ai-memory')
  const input = page.getByTestId('memory-instructions-input')
  const save = page.getByTestId('memory-instructions-save')
  await input.fill('提醒早上发')
  await save.click()
  await expect(page.getByText('已保存，AI 下次做事就按这个来', { exact: true })).toBeVisible()
  await input.fill('提醒下午发')
  // 框里有没保存的字时不给看以前的样子，免得恢复把正在写的字换掉。
  await expect(page.getByTestId('memory-instructions-history')).toHaveCount(0)
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/api/ops/set_ai_instructions') && r.ok()),
    save.click()
  ])

  await page.getByTestId('memory-instructions-history').click()
  const versions = page.getByTestId('memory-versions')
  await versions.locator('summary').first().click()
  await expect(versions.getByTestId('memory-version-content')).toContainText('提醒早上发')
  await versions.getByRole('button', { name: '恢复成这一版' }).click()
  await expect(input).toHaveValue('提醒早上发')
  await expect(save).toBeDisabled()
})

test('夜间整理的主题页保留已替代条目，可看版本和恢复', async ({ page }, testInfo) => {
  const path = 'topics/coupon.md'
  const title = '团购券交办'
  const updatedAt = '2026-11-29T03:00:00+08:00'
  const earlier = '# 团购券交办\n- 2026-11-27 临近撤销先找前台'
  const current = '# 团购券交办\n- 已替代（2026-11-28）2026-11-27 临近撤销先找前台\n- 2026-11-28 临近撤销先找店长'
  const topic = { path, title, source: 'auto', durable: true, kind: '', bytes: 143, updated_at: updatedAt }
  const version = { id: 'test-topic-version', path, origin: 'consolidate', action: 'consolidate', existed: true, created_at: updatedAt }
  await page.setViewportSize({ width: 1366, height: 900 })
  await page.route('**/api/ops/list_ai_memory', route => route.fulfill({ json: { files: [topic] } }))
  await page.route('**/api/ops/get_ai_memory_file', (route) => {
    const request = route.request().postDataJSON() as { path: string }
    return route.fulfill({ json: request.path === path
      ? { ...topic, exists: true, content: current }
      : { path: request.path, exists: false, content: '' } })
  })
  await page.route('**/api/ops/list_ai_memory_versions', route => route.fulfill({ json: { versions: [version] } }))
  await page.route('**/api/ops/get_ai_memory_version', route => route.fulfill({ json: { ...version, content: earlier } }))
  await page.route('**/api/ops/restore_ai_memory_version', route => route.fulfill({ json: { ...topic, exists: true, content: earlier } }))

  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  const row = page.locator(`[data-memory-file="${path}"]`)
  await expect(row).toContainText('主题页 · 夜间整理')
  await row.locator('summary').click()
  const content = row.getByTestId('memory-file-content')
  await expect(content).toContainText('已替代（2026-11-28）')
  await expect(content).toContainText('临近撤销先找店长')
  await expect(row.getByRole('button', { name: '改这条' })).toHaveCount(0)
  await expect(row.getByRole('button', { name: '删掉这条' })).toHaveCount(0)
  await page.screenshot({ path: testInfo.outputPath('topic-detail-1366.png') })

  await page.setViewportSize({ width: 1024, height: 768 })
  await row.getByRole('button', { name: '以前的样子' }).click()
  const history = page.getByTestId('memory-versions')
  await expect(history).toContainText('AI 整理记忆时改写了')
  await history.locator('summary').click()
  await expect(history.getByTestId('memory-version-content')).toContainText('临近撤销先找前台')
  await page.screenshot({ path: testInfo.outputPath('topic-history-1024.png') })
  await history.getByRole('button', { name: '恢复成这一版' }).click()
  await expect(content).toContainText('临近撤销先找前台')
  await expect(content).not.toContainText('已替代')
})

test('夜间整理总结的常驻规矩单独一节，只能看和看以前的样子', async ({ page }, testInfo) => {
  const updatedAt = '2026-11-30T03:00:00+08:00'
  const earlier = '- 团购券先找核销的人（topics/coupon.md）\n'
  const current = '- 团购券先找核销的人（topics/coupon.md）\n- 提醒合成一条早上发（topics/remind.md）\n'
  const core = { path: 'core.md', title: '', source: 'auto', durable: true, kind: '', bytes: 120, updated_at: updatedAt }
  const version = { id: 'test-core-version', path: 'core.md', origin: 'consolidate', action: 'consolidate', existed: true, created_at: updatedAt }
  await page.setViewportSize({ width: 1366, height: 900 })
  await page.route('**/api/ops/list_ai_memory', route => route.fulfill({ json: { files: [core] } }))
  await page.route('**/api/ops/get_ai_memory_file', (route) => {
    const request = route.request().postDataJSON() as { path: string }
    return route.fulfill({ json: request.path === 'core.md'
      ? { ...core, exists: true, content: current }
      : { path: request.path, exists: false, content: '' } })
  })
  await page.route('**/api/ops/list_ai_memory_versions', route => route.fulfill({ json: { versions: [version] } }))
  await page.route('**/api/ops/get_ai_memory_version', route => route.fulfill({ json: { ...version, content: earlier } }))
  await page.route('**/api/ops/restore_ai_memory_version', route => route.fulfill({ json: { ...core, exists: true, content: earlier } }))

  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  const section = page.getByTestId('memory-core')
  const rules = section.getByTestId('memory-core-rules')
  await expect(rules.getByRole('listitem')).toHaveText(['团购券先找核销的人', '提醒合成一条早上发'])
  await expect(rules).not.toContainText('topics/')
  await expect(page.locator('[data-memory-file="core.md"]')).toHaveCount(0)
  await expect(section.getByRole('button', { name: /改|删/ })).toHaveCount(0)
  await page.screenshot({ path: testInfo.outputPath('core-1366.png') })

  await page.setViewportSize({ width: 1024, height: 768 })
  await section.getByTestId('memory-core-history').click()
  const history = page.getByTestId('memory-versions')
  await expect(history).toContainText('AI 整理记忆时改写了')
  await history.locator('summary').click()
  await history.getByRole('button', { name: '恢复成这一版' }).click()
  await expect(rules.getByRole('listitem')).toHaveText(['团购券先找核销的人'])
})

test('没有常驻规矩时不显示那一节', async ({ page }) => {
  await page.route('**/api/ops/list_ai_memory', route => route.fulfill({ json: { files: [] } }))
  await page.route('**/api/ops/get_ai_memory_file', (route) => {
    const request = route.request().postDataJSON() as { path: string }
    return route.fulfill({ json: { path: request.path, exists: false, content: '' } })
  })
  await login(page, owner.account, owner.password)
  await page.goto('/ai-memory')
  await expect(page.getByTestId('memory-instructions')).toBeVisible()
  await expect(page.getByTestId('memory-core')).toHaveCount(0)
})
