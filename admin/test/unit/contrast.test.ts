import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

// 灰字和底色都从 main.css 读，改了色值这里就重新算（工单 #542）：WCAG 2.2 AA 正文要 4.5:1。
const css = readFileSync(new URL('../../app/assets/css/main.css', import.meta.url), 'utf8')

function token(name: string) {
  const match = css.match(new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6})`))
  if (!match) throw new Error(`main.css 里没有 --${name}`)
  return match[1]!
}

function rgbaToken(name: string) {
  const match = css.match(new RegExp(`--${name}:\\s*rgba\\(\\s*(\\d+)\\s*,\\s*(\\d+)\\s*,\\s*(\\d+)\\s*,\\s*([\\d.]+)\\s*\\)`))
  if (!match) throw new Error(`main.css 里没有 --${name}`)
  return [Number(match[1]), Number(match[2]), Number(match[3]), Number(match[4])] as const
}

function composite(rgba: readonly [number, number, number, number], bgHex: string) {
  const [r, g, b, a] = rgba
  const [br, bg, bb] = [1, 3, 5].map(i => parseInt(bgHex.slice(i, i + 2), 16))
  const hex = [
    Math.round(r * a + br! * (1 - a)),
    Math.round(g * a + bg! * (1 - a)),
    Math.round(b * a + bb! * (1 - a))
  ].map(v => v.toString(16).padStart(2, '0')).join('')
  return `#${hex}`
}

function luminance(hex: string) {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!
}

function ratio(a: string, b: string) {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi! + 0.05) / (lo! + 0.05)
}

// 灰字会落在的底：页面、侧栏、bg-muted、bg-elevated（含 AI 面板）、提醒条、泳道、行悬停、输入框的暖灰填充（占位字）。
const surfaces = ['color-page', 'color-side', 'ui-bg-muted', 'ui-bg-elevated', 'color-ai-soft', 'color-notice', 'color-lane', 'color-row-hover', 'color-field']

describe('灰字对比度', () => {
  for (const text of ['ui-text-toned', 'ui-text-muted', 'ui-text-dimmed']) {
    for (const surface of surfaces) {
      it(`${text} 在 ${surface} 上 ≥ 4.5:1`, () => {
        expect(ratio(token(text), token(surface))).toBeGreaterThanOrEqual(4.5)
      })
    }
  }

  it('bg-tag-gray 上只有 text-toned 够 4.5:1，说明字用它', () => {
    expect(ratio(token('ui-text-toned'), token('color-tag-gray'))).toBeGreaterThanOrEqual(4.5)
  })

  // 分段选择器的底槽（URadioGroup、MethodPicker）是 bg-accented：没选中的字用 text-toned，text-muted 在上面不够。
  it('bg-accented 上 text-toned ≥ 4.5:1', () => {
    expect(ratio(token('ui-text-toned'), token('ui-bg-accented'))).toBeGreaterThanOrEqual(4.5)
  })

  // bg-selected 是半透明暖灰：叠加在白纸底（视图页签、弹层选中项）上 text-muted 和 text-toned 都够；
  // 叠加在侧栏暖灰底（.side-on）上 text-muted 只有 ~4.38:1，计数等次要文字用 text-toned（~5.21:1）。
  it('bg-selected 叠在 color-page 上 text-muted / text-toned ≥ 4.5:1', () => {
    const onPage = composite(rgbaToken('color-selected'), token('color-page'))
    expect(ratio(token('ui-text-muted'), onPage)).toBeGreaterThanOrEqual(4.5)
    expect(ratio(token('ui-text-toned'), onPage)).toBeGreaterThanOrEqual(4.5)
  })

  it('bg-selected 叠在 color-side 上 text-toned ≥ 4.5:1', () => {
    const onSide = composite(rgbaToken('color-selected'), token('color-side'))
    expect(ratio(token('ui-text-toned'), onSide)).toBeGreaterThanOrEqual(4.5)
  })

  it('描边用的项目色在白底和泳道上 ≥ 3:1', () => {
    for (const kind of ['cut', 'dye', 'perm', 'care', 'goods']) {
      for (const surface of ['color-page', 'color-lane']) expect(ratio(token(`color-${kind}-edge`), token(surface))).toBeGreaterThanOrEqual(3)
    }
  })

  it('输入框、勾选框和关着的开关的边 ≥ 3:1', () => {
    for (const surface of ['color-page', 'color-side', 'color-field']) expect(ratio(token('ui-border-field'), token(surface))).toBeGreaterThanOrEqual(3)
  })

  it('占位斜纹上的字用 text-muted，≥ 4.5:1', () => {
    expect(ratio(token('ui-text-muted'), token('color-hatch'))).toBeGreaterThanOrEqual(4.5)
  })

  // 收入构成是一条连着的色带，色块上不压字：从深到浅，挨着的两段要看得出分界。
  it('四种项目色从深到浅，相邻两档亮度差 ≥ 1.4:1', () => {
    const kinds = ['color-dye', 'color-perm', 'color-care', 'color-cut'].map(token)
    for (let i = 1; i < kinds.length; i++) {
      expect(luminance(kinds[i]!)).toBeGreaterThan(luminance(kinds[i - 1]!))
      expect(ratio(kinds[i]!, kinds[i - 1]!)).toBeGreaterThanOrEqual(1.4)
    }
  })
})
