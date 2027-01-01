import { expect, test, type Page } from '@playwright/test'
import { aiPanel, mockAiChat, type ChatBody } from './fixtures/aiMock'
import { loginOwner } from './fixtures/ui'

// 上传、读图、技能列表走真实后端；只有 AI 的回话是假的。
async function pngOf(page: Page, width: number, height: number) {
  const url = await page.evaluate(([w, h]) => {
    const canvas = document.createElement('canvas')
    canvas.width = w!
    canvas.height = h!
    const context = canvas.getContext('2d')!
    context.fillStyle = '#336699'
    context.fillRect(0, 0, w!, h! / 2)
    return canvas.toDataURL('image/png')
  }, [width, height])
  return Buffer.from(url.split(',')[1]!, 'base64')
}

async function openPanel(page: Page) {
  const bodies: ChatBody[] = []
  const { conversations } = await mockAiChat(page, (body) => {
    bodies.push(body)
    return { reply: '看到了。', title: '看图' }
  })
  await loginOwner(page)
  await page.getByTestId('ai-fab').click()
  return { panel: aiPanel(page), bodies, conversations }
}

test('加图片和文件：先缩小再传，能去掉，没打字也能发，发出后点开看大图', async ({ page }) => {
  const { panel, bodies } = await openPanel(page)
  await panel.getByTestId('ai-add').click()
  await expect(page.getByRole('menuitem', { name: '图片' })).toContainText('别拍到顾客手机号')
  await expect(page.getByRole('menuitem', { name: '文件' })).toContainText('手机号会打码')
  const chooser = page.waitForEvent('filechooser')
  await page.getByRole('menuitem', { name: '图片' }).click()
  await (await chooser).setFiles({ name: '单据.png', mimeType: 'image/png', buffer: await pngOf(page, 4000, 3000) })
  const items = panel.getByTestId('ai-composer').locator('xpath=..').getByTestId('ai-attachment')
  await expect(items.getByRole('button', { name: '查看大图：单据.png' })).toBeEnabled()
  const width = await items.locator('img').evaluate((el: HTMLImageElement) => el.naturalWidth)
  expect(width).toBeGreaterThan(1000)
  expect(width).toBeLessThan(2000)

  await panel.getByTestId('ai-file-input').setInputFiles({ name: '价目.csv', mimeType: 'text/csv', buffer: Buffer.from('项目,价格\n剪发,68\n') })
  await expect(items).toHaveCount(2)
  await items.nth(1).getByRole('button', { name: '去掉 价目.csv' }).click()
  await expect(items).toHaveCount(1)

  await panel.getByTestId('ai-send').click()
  await expect(panel.getByTestId('ai-reply')).toHaveText('看到了。')
  await expect(items).toHaveCount(0)
  expect(bodies[0]).toMatchObject({ content: '看一下这张图' })
  expect(bodies[0]!.attachment_ids).toHaveLength(1)
})

test('读不了的文件：说明原因，不占位置', async ({ page }) => {
  const { panel } = await openPanel(page)
  await panel.getByTestId('ai-file-input').setInputFiles({ name: '合同.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-1.4 x') })
  await expect(page.getByText(/只能发图片/).first()).toBeVisible()
  await expect(panel.getByTestId('ai-attachment')).toHaveCount(0)
  await panel.getByTestId('ai-file-input').setInputFiles({ name: '坏图.png', mimeType: 'image/png', buffer: Buffer.from('not an image') })
  await expect(page.getByText('这张图片打不开，请换成 JPG 或 PNG').first()).toBeVisible()
  await expect(panel.getByTestId('ai-attachment')).toHaveCount(0)
})

test('粘贴截图、拖进面板都能加；从表格复制的格子按字粘贴', async ({ page }) => {
  const { panel } = await openPanel(page)
  const png = (await pngOf(page, 40, 30)).toString('base64')
  const fire = (testid: string, type: 'paste' | 'drop', text = '') => panel.getByTestId(testid).evaluate((el, { png, type, text }) => {
    const data = new DataTransfer()
    data.items.add(new File([Uint8Array.from(atob(png), c => c.charCodeAt(0))], '截图.png', { type: 'image/png' }))
    if (text) data.setData('text/plain', text)
    el.dispatchEvent(type === 'paste'
      ? new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true })
      : new DragEvent('drop', { dataTransfer: data, bubbles: true, cancelable: true }))
  }, { png, type, text })
  await fire('ai-input', 'paste')
  await expect(panel.getByTestId('ai-attachment')).toHaveCount(1)
  await fire('ai-messages', 'drop')
  await expect(panel.getByTestId('ai-attachment')).toHaveCount(2)
  await fire('ai-input', 'paste', '剪发 68')
  await expect(panel.getByRole('button', { name: '查看大图：截图.png' })).toHaveCount(2)
  await expect(panel.getByTestId('ai-attachment')).toHaveCount(2)
})

test('选技能：输入框上面标出来，随这句话发出去，发完就收起', async ({ page }) => {
  const { panel, bodies } = await openPanel(page)
  // 放慢页面：菜单收起得晚时，焦点也要留在输入框。
  await (await page.context().newCDPSession(page)).send('Emulation.setCPUThrottlingRate', { rate: 8 })
  await panel.getByTestId('ai-add').click()
  await page.getByRole('menuitem', { name: '技能' }).press('ArrowRight')
  await page.getByRole('menuitem', { name: '日结对账' }).click()
  await expect(panel.getByTestId('ai-skill')).toHaveText('技能：日结对账')
  await expect(panel.getByTestId('ai-input')).toBeFocused()
  await panel.getByTestId('ai-input').fill('今天对不上')
  await panel.getByTestId('ai-input').press('Enter')
  await expect(panel.getByTestId('ai-reply')).toBeVisible()
  await expect(panel.getByTestId('ai-skill')).toHaveCount(0)
  expect(bodies[0]).toMatchObject({ content: '今天对不上', skill: 'daily_close' })
})
