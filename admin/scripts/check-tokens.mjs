// 档位守门（DESIGN.md「令牌」）：扫 app/ 下的 .vue、.ts、.css，档外的字号、圆角、阴影、间距直接报错。
// 档位：字号 xs 12、meta 13、sm 14、base 15、lead 18、figure 20、title 26、item 26、name 44、amount 56，tile 照片墙的分钟数、unit 大金额里的 ¥、clock 只给登录页钟点；圆角 tick 5、md 8、photo 10、card 12、sheet 16、bubble 20、full、none；
// 阴影 line、paper、lift、sheet、picked、dock、none，或只画一道描边的 shadow-[inset_…]（不带逗号，不叠投影）；字重 normal、medium、semibold；
// 间距固定三组档位：微调 0/0.5/1/1.5/2/2.5/3，组内 4/5/6，区块与栏间 8/10/12/16/18（不写档外数字、半档和任意 [Npx]）。
// 再加几条「全站一种写法」（DESIGN.md 组件约定、页面骨架）：输入类控件除了 ghost 不另设 variant、次要按钮一律 ghost、钟点不用原生 type="time"；宽度只有铺满、table、narrow 三档，页面不自己写 mx-auto、max-w；
// 「还没有……」这类空状态不手写灰字，一律用 EmptyState。
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { pathToFileURL } from 'node:url'

const root = new URL('../app/', import.meta.url).pathname
const B = String.raw`(?<=^|[\s"'\`:!(])`
const E = String.raw`(?=$|[\s"'\`/)!])`
const SPACING_TIERS = new Set(['0', '0.5', '1', '1.5', '2', '2.5', '3', '4', '5', '6', '8', '10', '12', '16', '18'])
const rules = [
  [new RegExp(B + String.raw`text-(2xs|section|lg|xl|[2-9]xl|greet|hero|\[\d[^\]]*\])` + E, 'g'), '字号不在档位里（xs meta sm base lead figure title item name amount）'],
  [new RegExp(B + String.raw`rounded(-[tblrse]{1,2})?(-(xs|sm|lg|xl|[2-9]xl|tag|\[[^\]]+\]))?` + E, 'g'), '圆角只有 rounded-md、rounded-tick、rounded-photo、rounded-card、rounded-sheet、rounded-bubble、rounded-full'],
  [new RegExp(B + String.raw`shadow-(2xs|xs|sm|md|lg|xl|2xl|inner|card|float|raised)` + E, 'g'), '阴影只有 shadow-line、shadow-paper、shadow-lift、shadow-sheet、shadow-picked、shadow-dock'],
  [new RegExp(B + String.raw`shadow-\[([^\]]+)\]` + E, 'g'), '任意阴影只能是一道 inset 描边',
    v => v.startsWith('inset_') && !v.replace(/\([^)]*\)/g, '').includes(',') && !/_\d+px_\d+px_[1-9]/.test(v.replace(/\([^)]*\)/g, ''))],
  [new RegExp(B + String.raw`font-(thin|extralight|light|bold|extrabold|black)` + E, 'g'), '字重只用 400、500、600'],
  [new RegExp(B + String.raw`-?(?:m|p|mt|mb|ml|mr|ms|me|mx|my|pt|pb|pl|pr|ps|pe|px|py|gap|gap-x|gap-y|space-x|space-y)-(\[[^\]]+\]|\d+(?:\.\d+)?)` + E, 'g'), '间距不在固定档位里（微调 0/0.5/1/1.5/2/2.5/3，组内 4/5/6，区块 8/10/12/16/18）',
    v => SPACING_TIERS.has(v)],
  // 同一种东西只留一个名字（DESIGN.md「统一写法」）。
  [new RegExp(B + String.raw`(border(?:-[tblrsexy])?|divide)-(default|muted)` + E, 'g'), '分隔线只写 border-line、divide-line'],
  [/超时未到/g, '顾客没来写「未到」，带时间用 lateCustomerText；「超时」只说服务做过了时间'],
  [/\bbg-selected\b/g, '选中底色只有 bg-picked'],
  [/\bbg-\(--color-(row-hover|hover|picked|fill)\)/g, '有现成的类名，写 bg-row-hover、bg-hover、bg-picked、bg-fill'],
  // Nuxt UI 只给 bg- 配了这几档灰，写成 fill-、stroke- 不会生成样式，SVG 就按默认画成纯黑。
  [new RegExp(B + String.raw`(fill|stroke)-(elevated|accented|muted|toned|dimmed|highlighted)` + E, 'g'), '这个类没有样式、会画成纯黑，写成 fill-(--ui-bg-elevated) 这样的变量'],
  [/font-size:\s*([^;}'"]+)/g, '字号不在档位里', v => /^(12|13|14|15|18|20|22|24|26|38|46|56)px$|^var\(--text-(xs|meta|sm|base|lead|figure|title|item|name|amount|tile|unit|clock)\)$/.test(v)],
  [/border-radius:\s*([^;}'"]+)/g, '圆角不在档位里', v => /^(0|4px|8px|9px|0 9px 9px 0|10px|12px|16px|20px|999px|50%|var\(--(ui-radius|radius-(tick|photo|card|sheet|bubble))\))$/.test(v)]
]

function* files(dir) {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) yield* files(path)
    else if (/\.(vue|ts|css)$/.test(name) && !name.endsWith('.d.ts') && name !== 'fonts.css') yield path
  }
}

const FIELD_TAG = /<(UInput|UTextarea|USelect|USelectMenu|UInputNumber|UInputMenu)\b(?:[^>"]|"[^"]*")*?\s(?::variant="|variant="(?!ghost"))/g
// 列表行里直接改名的输入框和文字一样贴左、没有底：variant="none" 加 px-0。
const inlineField = tag => /\bvariant="none"/.test(tag) && /\bpx-0\b/.test(tag)
const wholeTag = (text, index) => text.slice(index).match(/^<\w+(?:[^>"]|"[^"]*")*>/)?.[0] ?? ''
// 按钮只有实心（主操作）和 ghost 两种，动态写的 :variant="a ? 'solid' : 'outline'" 也算。
const BUTTON_TAG = /<UButton\b(?:[^>"]|"[^"]*")*?\s:?variant="(?:[^"]*')?(outline|soft|subtle)\b/g
// 一张纸的页面自己居中一窄栏（DESIGN.md 内容模式「登录」），不归宽度三档管。
const PAPER_PAGES = new Set(['pages/login.vue', 'pages/forbidden.vue'])
// 属性值里可能有 =>（:class="x => ..."），所以引号里的内容整段跳过；文字可以直接写，也可以写在 {{ a ? '没有找到' : … }} 里。
const EMPTY_TEXT = /<(p|div|span|li)\b(?:[^>"]|"[^"]*")*?\bclass="[^"]*\btext-(muted|dimmed)\b[^"]*"(?:[^>"]|"[^"]*")*>\s*(?:\{\{[^}]*?['`])?[^<{'`，。；]{0,6}?(还没有|没有|暂无)/g
// 表格、下拉自己的空插槽也用 EmptyState，不直接写字。
const SLOT_EMPTY = /<template\b(?:[^>"]|"[^"]*")*?\s(?:#empty|v-slot:empty)(?:="[^"]*")?(?:\s(?:[^>"]|"[^"]*")*)?>\s*[^<\s]/g

// 统一写法（DESIGN.md「统一写法」）：这几样有公用的一份，不在页面里另写。
const TAG_BG = /\bclass="tag\b[^"]*\b(bg-[\w-]+)/g
const HAND_SHOW_ALL = /(?:>|[`'"])\s*(展开全部)/g
const HAND_TABS = /<button\b(?=(?:[^>"]|"[^"]*")*\sv-for=)(?=(?:[^>"]|"[^"]*")*\bclass="[^"]*\btap-area\b)(?=(?:[^>"]|"[^"]*")*\s:?aria-pressed=)/g
const EMPTY_STOP = /<EmptyState\b(?:[^>"]|"[^"]*")*?\btitle="[^"]*(。)"/g

// 整个文件一起看的规则（标签可能跨行）。path 是相对 app/ 的路径。
function fileRules(path, text) {
  const out = []
  const lineOf = index => text.slice(0, index).split('\n').length
  // 组合控件（AI 指令框）外面那层才是输入框：前三行写「one-input-exempt: 理由」就不拦，理由不能空。
  // 时间轴里「两小时内没有预约」这种是一行状态、不是列表空了：前三行写「empty-state-exempt: 理由」就不拦。
  const exempt = (index, mark) => new RegExp(`${mark}:\\s*[^\\s-]`).test(text.slice(0, index).split('\n').slice(-4).join('\n'))
  for (const m of text.matchAll(FIELD_TAG)) if (!exempt(m.index, 'one-input-exempt') && !inlineField(wholeTag(text, m.index))) out.push({ line: lineOf(m.index), match: m[1], why: '输入类控件只有两种：弹窗和表单里不写 variant，页面上写 variant="ghost"' })
  for (const m of text.matchAll(BUTTON_TAG)) out.push({ line: lineOf(m.index), match: m[1], why: '次要按钮一律 variant="ghost"，不用描边和灰底' })
  for (const m of text.matchAll(/\btype="time"/g)) out.push({ line: lineOf(m.index), match: m[0], why: '钟点用 TimeInput，不用原生 type="time"' })
  for (const m of text.matchAll(/\bwidth:\s*'wide'/g)) out.push({ line: lineOf(m.index), match: m[0], why: '宽度只有三档：铺满，或 width: \'table\'、\'narrow\'' })
  if (path.startsWith('pages/') && !PAPER_PAGES.has(path)) {
    for (const m of text.matchAll(/\bclass="[^"]*\b(max-w-(\[\d+px\]|[2-7]xl|screen-\w+))[^"]*"/g)) {
      out.push({ line: lineOf(m.index), match: m[1], why: '页面不自己定宽度，用 definePageMeta 的 width' })
    }
  }
  for (const m of text.matchAll(TAG_BG)) out.push({ line: lineOf(m.index), match: m[1], why: '状态字不画底：平常只写 tag，要处理的加 tag-notice，急的加 tag-urgent' })
  if (path !== 'components/ShowAll.vue') for (const m of text.replace(/<!--[\s\S]*?-->/g, c => c.replace(/[^\n]/g, ' ')).matchAll(HAND_SHOW_ALL)) out.push({ line: lineOf(m.index), match: m[1], why: '「展开全部 N 个」用 ShowAll' })
  if (path !== 'components/ViewTabs.vue') for (const m of text.matchAll(HAND_TABS)) out.push({ line: lineOf(m.index), match: 'aria-pressed', why: '切换视图用 ViewTabs，标题旁边的加 small' })
  for (const m of text.matchAll(EMPTY_STOP)) out.push({ line: lineOf(m.index), match: m[1], why: '空状态不带句号' })
  for (const m of text.matchAll(EMPTY_TEXT)) if (!exempt(m.index, 'empty-state-exempt')) out.push({ line: lineOf(m.index), match: m[3], why: '空状态用 EmptyState' })
  for (const m of text.matchAll(SLOT_EMPTY)) if (!exempt(m.index, 'empty-state-exempt')) out.push({ line: lineOf(m.index), match: m[0], why: '空插槽用 EmptyState' })
  return out
}

// 颜色守门：components/ 和 pages/ 里不写裸十六进制色值或 Tailwind 默认色板/纯黑类，统一用设计令牌；
// 确需例外（如打印样式强制纯黑）在前三行写「color-token-exempt: 理由」。
const COLOR_HEX = /(?<=[:\s"'([,=])#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})(?![0-9a-zA-Z_-])/g
const COLOR_PALETTE = new RegExp(
  B + String.raw`(?:bg|text|border|ring|fill|stroke|outline|divide|decoration|accent|caret|from|via|to)-(?:(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-(?:50|[1-9]00|950)|black)` + E,
  'g'
)

function stripInlineComments(line) {
  return line
    .replace(/<!--.*?-->/g, '')
    .replace(/\/\*.*?\*\//g, '')
    .replace(/(^|[^:])\/\/.*$/, '$1')
}

function hasColorExempt(lines, lineIndex) {
  const window = lines.slice(Math.max(0, lineIndex - 3), lineIndex + 1).join('\n')
  return /color-token-exempt:\s*[^\s*-]/.test(window)
}

// 一个文件里所有档外的写法：[{ line, match, why }]。
export function checkSource(path, text) {
  const out = []
  const checkColors = path.startsWith('components/') || path.startsWith('pages/')
  const lines = text.split('\n')
  lines.forEach((line, i) => {
    if (/^\s*(\/\/|\/\*|\*)/.test(line)) return
    for (const [re, why, ok] of rules) {
      for (const m of line.matchAll(re)) {
        if (ok && ok(m[1].trim())) continue
        // 对象键（例如 twMergeConfig 里的 'rounded':）不是类名。
        if (/^['"]?:/.test(line.slice(m.index + m[0].length))) continue
        out.push({ line: i + 1, match: m[0], why })
      }
    }
    if (checkColors && !hasColorExempt(lines, i)) {
      const code = stripInlineComments(line)
      if (!/^\s*<template\b/.test(code)) {
        for (const m of code.matchAll(COLOR_HEX)) {
          out.push({ line: i + 1, match: m[0], why: '不写裸色值，用 DESIGN.md 颜色令牌（如 var(--color-*)）' })
        }
      }
      for (const m of code.matchAll(COLOR_PALETTE)) {
        out.push({ line: i + 1, match: m[0], why: '不用 Tailwind 默认色板或纯黑，用语义令牌（如 text-default、border-inverted、bg-elevated）' })
      }
    }
  })
  if (path.endsWith('.vue')) out.push(...fileRules(path, text))
  return out
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? '').href) {
  let bad = 0
  for (const path of files(root)) {
    for (const v of checkSource(relative(root, path), readFileSync(path, 'utf8'))) {
      bad++
      console.log(`${relative(root, path)}:${v.line}  ${v.match}  ${v.why}`)
    }
  }
  if (bad) {
    console.log(`\n${bad} 处档外的值。档位见 DESIGN.md「档位」。`)
    process.exit(1)
  }
  console.log('档位检查通过')
}
