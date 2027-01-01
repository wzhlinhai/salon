import { expect, type Page } from '@playwright/test'

// 横纵红线验收（DESIGN.md「验收」）：
// 1. 量化检查：用浏览器真实几何坐标（getBoundingClientRect）抓肉眼容易漏掉的 2–4px 错位
//    （侧栏纵轴、侧栏顶线与正文首行齐平、两栏同层分区标题齐平、零横向溢出）。
// 2. 视觉叠加：REDLINE=1 截验收图时，把上述横纵参考线和像素差标在画面上，打开图一眼就能看清。

export interface RedlineIssue {
  kind: 'axis' | 'header' | 'columns' | 'overflow'
  message: string
  delta: number
}

interface GuideLine {
  orientation: 'v' | 'h'
  pos: number
  label: string
  bad?: boolean
}

export interface RedlineReport {
  issues: RedlineIssue[]
  guides: GuideLine[]
}

export async function measureRedlines(page: Page): Promise<RedlineReport> {
  return page.evaluate(() => {
    const issues: RedlineIssue[] = []
    const guides: GuideLine[] = []
    const r = (n: number) => Math.round(n * 10) / 10
    const visible = (el: Element | null): el is HTMLElement => {
      if (!(el instanceof HTMLElement)) return false
      const style = getComputedStyle(el)
      if (style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) === 0) return false
      const rect = el.getBoundingClientRect()
      return rect.width > 0.5 && rect.height > 0.5
    }
    const centerX = (rect: DOMRect) => rect.left + rect.width / 2
    const centerY = (rect: DOMRect) => rect.top + rect.height / 2

    // 1. 零横向溢出
    const overflow = Math.round(document.documentElement.scrollWidth - window.innerWidth)
    if (overflow > 0) {
      issues.push({ kind: 'overflow', message: `页面横向溢出 ${overflow}px`, delta: overflow })
    }

    // 2. 侧栏纵轴对齐（桌面端）
    const nav = document.querySelector('[data-testid="side-nav"]')
    const storeName = document.querySelector('[data-testid="store-name"]')
    const personalBtn = document.querySelector('aside [data-testid="personal-menu"]')
    const navIcons = Array.from(nav?.querySelectorAll('[data-nav-icon]') ?? []).filter(visible)
    const navLabels = Array.from(nav?.querySelectorAll('[data-nav-label]') ?? []).filter((el): el is HTMLElement => {
      if (!(el instanceof HTMLElement)) return false
      const rect = el.getBoundingClientRect()
      // sr-only 在窄侧栏（<=1150px）下宽 1px，不算可见文字。
      return rect.width > 4 && rect.height > 4
    })
    const avatar = personalBtn?.querySelector('[data-personal-avatar]') ?? null
    const personalName = personalBtn?.querySelector('[data-personal-name]') ?? null

    if (navIcons.length) {
      const iconCenters = navIcons.map(el => centerX(el.getBoundingClientRect()))
      const iconSpread = r(Math.max(...iconCenters) - Math.min(...iconCenters))
      const firstIconRect = navIcons[0]!.getBoundingClientRect()
      const firstIconCx = centerX(firstIconRect)
      if (iconSpread > 1) {
        issues.push({ kind: 'axis', message: `侧栏导航图标中心未对齐（差 ${iconSpread}px）`, delta: iconSpread })
      }

      if (visible(avatar)) {
        const avatarCx = centerX(avatar.getBoundingClientRect())
        const delta = r(Math.abs(avatarCx - firstIconCx))
        const bad = delta > 1
        guides.push({ orientation: 'v', pos: firstIconCx, label: `icon/avatar cx=${Math.round(firstIconCx)} Δ${delta}`, bad })
        if (bad) {
          issues.push({ kind: 'axis', message: `个人头像中心(${r(avatarCx)})与导航图标中心(${r(firstIconCx)})错位 ${delta}px`, delta })
        }
      } else {
        guides.push({ orientation: 'v', pos: firstIconCx, label: `icon cx=${Math.round(firstIconCx)}` })
      }

      const logo = document.querySelector('aside [data-testid="store-logo"]')
      if (logo) {
        const delta = r(Math.abs(centerX(logo.getBoundingClientRect()) - firstIconCx))
        if (delta > 1) issues.push({ kind: 'axis', message: `店标中心与导航图标中心错位 ${delta}px`, delta })
      }

      if (visible(storeName) && navLabels.length) {
        // 店名左缘对齐导航文字左缘：店标占图标那一列，店名占文字那一列。
        const storeLeft = storeName.getBoundingClientRect().left + parseFloat(getComputedStyle(storeName).paddingLeft)
        const labelLeft = navLabels[0]!.getBoundingClientRect().left
        const delta = r(Math.abs(storeLeft - labelLeft))
        const bad = delta > 1
        guides.push({ orientation: 'v', pos: storeLeft, label: `side left=${Math.round(storeLeft)} Δ${delta}`, bad })
        if (bad) {
          issues.push({ kind: 'axis', message: `侧栏店名左缘(${r(storeLeft)})与导航文字左缘(${r(labelLeft)})错位 ${delta}px`, delta })
        }
      }
    }

    if (navLabels.length) {
      const labelLefts = navLabels.map(el => el.getBoundingClientRect().left)
      const labelSpread = r(Math.max(...labelLefts) - Math.min(...labelLefts))
      const firstLabelLeft = labelLefts[0]!
      if (labelSpread > 1) {
        issues.push({ kind: 'axis', message: `侧栏导航文字左缘未对齐（差 ${labelSpread}px）`, delta: labelSpread })
      }
      if (personalName instanceof HTMLElement && personalName.getBoundingClientRect().width > 4) {
        const nameLeft = personalName.getBoundingClientRect().left
        const delta = r(Math.abs(nameLeft - firstLabelLeft))
        const bad = delta > 1
        guides.push({ orientation: 'v', pos: firstLabelLeft, label: `nav text x=${Math.round(firstLabelLeft)} Δ${delta}`, bad })
        if (bad) {
          issues.push({ kind: 'axis', message: `个人姓名左缘(${r(nameLeft)})与导航文字左缘(${r(firstLabelLeft)})错位 ${delta}px`, delta })
        }
      } else {
        guides.push({ orientation: 'v', pos: firstLabelLeft, label: `nav text x=${Math.round(firstLabelLeft)}` })
      }
    }

    // 3. 顶线水平齐平（宽侧栏店名中线 vs 正文首行标题/搜索框中线）
    const main = document.querySelector('#main')
    const headerCandidates = [
      '[data-testid="home-greeting"]',
      '[data-testid="booking-day-title"]',
      '[data-testid="page-header"] h1',
      '[data-testid="settings-search"]',
      '#main header h1',
      '#main header h2'
    ]
    let mainAnchor: HTMLElement | null = null
    for (const sel of headerCandidates) {
      const found = document.querySelector(sel)
      if (visible(found)) {
        mainAnchor = found
        break
      }
    }
    if (mainAnchor) {
      const mainRect = mainAnchor.getBoundingClientRect()
      guides.push({ orientation: 'v', pos: mainRect.left, label: `main x=${Math.round(mainRect.left)}` })
      if (visible(storeName)) {
        const storeRect = storeName.getBoundingClientRect()
        const delta = r(Math.abs(centerY(storeRect) - centerY(mainRect)))
        const bad = delta > 2
        guides.push({ orientation: 'h', pos: centerY(storeRect), label: `top cy=${Math.round(centerY(storeRect))} Δ${delta}`, bad })
        if (bad) {
          issues.push({ kind: 'header', message: `侧栏店名中线(${r(centerY(storeRect))})与正文首行中线(${r(centerY(mainRect))})错位 ${delta}px`, delta })
        }
      }
    }

    // 设置页：左侧搜索框与右侧二级标题同一水平中线。
    const settingsSearch = document.querySelector('[data-testid="settings-search"]')
    const settingsRightHead = main?.querySelector('section > header h2, div > header h2') ?? null
    if (visible(settingsSearch) && visible(settingsRightHead)) {
      const sRect = settingsSearch.getBoundingClientRect()
      const hRect = settingsRightHead.getBoundingClientRect()
      const delta = r(Math.abs(centerY(sRect) - centerY(hRect)))
      const bad = delta > 2
      guides.push({ orientation: 'h', pos: centerY(hRect), label: `settings head Δ${delta}`, bad })
      if (bad) {
        issues.push({ kind: 'header', message: `设置搜索框中线(${r(centerY(sRect))})与右侧标题中线(${r(centerY(hRect))})错位 ${delta}px`, delta })
      }
    }

    // 4. 两栏同层分区标题齐平（.home-two，和加了 data-columns 的栅格）
    const twoCols = Array.from(document.querySelectorAll('.home-two, [data-columns]')).filter(visible)
    for (const grid of twoCols) {
      const children = Array.from(grid.children).filter(visible)
      for (let i = 0; i + 1 < children.length; i += 2) {
        const leftBox = children[i]!
        const rightBox = children[i + 1]!
        const lRect = leftBox.getBoundingClientRect()
        const rRect = rightBox.getBoundingClientRect()
        // 仅在真正两列并排时检查（窄屏折成一列不检）。
        if (rRect.left < lRect.right - 4) continue
        const lHead = leftBox.querySelector('h2')
        const rHead = rightBox.querySelector('h2')
        if (!visible(lHead) || !visible(rHead)) continue
        const lHeadRect = lHead.getBoundingClientRect()
        const rHeadRect = rHead.getBoundingClientRect()
        // 只比对各自所在列最顶部那一个分区标题，避免深层子标题误判。
        if (lHeadRect.top - lRect.top > 24 || rHeadRect.top - rRect.top > 24) continue
        const delta = r(Math.abs(lHeadRect.top - rHeadRect.top))
        const bad = delta > 2
        guides.push({ orientation: 'h', pos: lHeadRect.top, label: `${lHead.textContent?.trim()}/${rHead.textContent?.trim()} Δ${delta}`, bad })
        if (bad) {
          issues.push({
            kind: 'columns',
            message: `两栏标题「${lHead.textContent?.trim()}」(${r(lHeadRect.top)})与「${rHead.textContent?.trim()}」(${r(rHeadRect.top)})顶部错位 ${delta}px`,
            delta
          })
        }
      }
    }

    return { issues, guides }
  })
}

export async function assertRedlines(page: Page, label: string) {
  const { issues } = await measureRedlines(page)
  expect(issues, `${label} 横纵红线未通过：\n${issues.map(i => `- [${i.kind}] ${i.message}`).join('\n')}`).toEqual([])
}

export async function clearRedlines(page: Page) {
  await page.evaluate(() => {
    document.querySelector('[data-redline-overlay]')?.remove()
  })
}

export async function drawRedlines(page: Page): Promise<RedlineReport> {
  await clearRedlines(page)
  const report = await measureRedlines(page)
  await page.evaluate((guides) => {
    const root = document.createElement('div')
    root.setAttribute('data-redline-overlay', 'true')
    Object.assign(root.style, {
      position: 'fixed',
      inset: '0',
      pointerEvents: 'none',
      zIndex: '99999',
      overflow: 'hidden',
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace'
    })

    let vSlot = 0
    let hSlot = 0
    for (const g of guides) {
      const color = g.bad ? '#e11d48' : 'rgba(244, 63, 94, 0.55)'
      const line = document.createElement('div')
      Object.assign(line.style, {
        position: 'fixed',
        background: 'transparent',
        ...(g.orientation === 'v'
          ? { top: '0', bottom: '0', left: `${g.pos}px`, width: '0', borderLeft: `1px ${g.bad ? 'solid' : 'dashed'} ${color}` }
          : { left: '0', right: '0', top: `${g.pos}px`, height: '0', borderTop: `1px ${g.bad ? 'solid' : 'dashed'} ${color}` })
      })
      root.appendChild(line)

      const tag = document.createElement('span')
      tag.textContent = g.label
      Object.assign(tag.style, {
        position: 'fixed',
        padding: '1px 4px',
        borderRadius: '3px',
        fontSize: '10px',
        lineHeight: '1.2',
        whiteSpace: 'nowrap',
        color: '#fff',
        background: g.bad ? '#e11d48' : 'rgba(225, 29, 72, 0.8)',
        ...(g.orientation === 'v'
          ? { left: `${g.pos + 2}px`, top: `${4 + (vSlot++ % 4) * 16}px` }
          : { right: '6px', top: `${g.pos + 2 + (hSlot++ % 2) * 14}px` })
      })
      root.appendChild(tag)
    }

    document.body.appendChild(root)
  }, report.guides)
  return report
}
