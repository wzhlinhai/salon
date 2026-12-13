// 临时：压测合并弹窗自己关掉的原因，合并前删掉。
import { expect, test } from '@playwright/test'
import { api, apiLogin, customerAction, hire, login, uniquePhone } from './helpers'

const log: string[] = []

test.beforeEach(async ({ page }) => {
  log.length = 0
  const t0 = Date.now()
  page.on('console', m => log.push(`${Date.now() - t0} console ${m.text()}`))
  page.on('request', r => r.url().includes('/api/ops/') && log.push(`${Date.now() - t0} req ${r.url().split('/').pop()} ${r.postData()?.slice(0, 80)}`))
  page.on('response', r => r.url().includes('/api/ops/') && log.push(`${Date.now() - t0} res ${r.url().split('/').pop()} ${r.status()}`))
  await page.addInitScript(() => {
    const d = (el: EventTarget | null) => {
      if (!(el instanceof Element)) return String(el)
      return `${el.tagName}${el.getAttribute('role') ? `[${el.getAttribute('role')}]` : ''}${el.getAttribute('aria-label') ? `"${el.getAttribute('aria-label')}"` : ''}${el.textContent ? `{${el.textContent.slice(0, 20)}}` : ''}`
    }
    const t = () => Math.round(performance.now())
    for (const type of ['keydown', 'pointerdown', 'pointerup', 'click', 'focusin', 'focusout']) {
      document.addEventListener(type, e => console.log(`[${t()}] ${type} ${(e as KeyboardEvent).key ?? ''} ${d(e.target)} active=${d(document.activeElement)}`), true)
    }
    for (const type of ['dismissableLayer.focusOutside', 'dismissableLayer.pointerDownOutside']) {
      document.addEventListener(type, e => console.log(`[${t()}] ${type} ${d(e.target)} prevented=${e.defaultPrevented}`), true)
    }
    new MutationObserver((records) => {
      for (const r of records) {
        for (const n of r.addedNodes) if (n instanceof Element && (n.matches('[role=dialog],[role=menu]') || n.querySelector('[role=dialog],[role=menu]'))) console.log(`[${t()}] added ${d(n.matches('[role=dialog],[role=menu]') ? n : n.querySelector('[role=dialog],[role=menu]'))}`)
        for (const n of r.removedNodes) if (n instanceof Element && (n.matches('[role=dialog],[role=menu]') || n.querySelector('[role=dialog],[role=menu]'))) console.log(`[${t()}] removed ${d(n.matches('[role=dialog],[role=menu]') ? n : n.querySelector('[role=dialog],[role=menu]'))}`)
        if (r.type === 'attributes' && r.target instanceof Element && r.target.getAttribute('role') === 'dialog') console.log(`[${t()}] attr ${r.attributeName}=${r.target.getAttribute(r.attributeName!)}`)
      }
    }).observe(document, { childList: true, subtree: true, attributes: true, attributeFilter: ['data-state'] })
  })
})

// eslint-disable-next-line no-empty-pattern
test.afterEach(async ({}, info) => {
  if (info.status !== info.expectedStatus) console.log(`---- ${info.title} #${info.repeatEachIndex}\n${log.join('\n')}`)
})

test('合并弹窗搜人', async ({ page }) => {
  const manager = await hire('店长')
  const token = await apiLogin(manager.account, manager.password)
  const suffix = Date.now()
  const keep = (await api(token, 'create_customer', { name: `保留顾客${suffix}`, phone: uniquePhone() })).customer
  const mergedName = `并入顾客${suffix}`
  await api(token, 'create_customer', { name: mergedName, phone: uniquePhone() })
  await login(page, manager.account, manager.password)
  await page.goto(`/customers/${keep.id}`)
  await customerAction(page, '合并重复顾客')
  await page.getByLabel('搜索另一位顾客', { exact: true }).fill(mergedName)
  await page.getByLabel('搜索另一位顾客', { exact: true }).press('Enter')
  await page.getByRole('button', { name: new RegExp(mergedName) }).click({ timeout: 8000 })
  await expect(page.getByRole('button', { name: '保留这位顾客' })).toHaveCount(2)
})
