import { describe, expect, it } from 'vitest'
// 守门脚本本身是 node 直接跑的 .mjs；这里只测它判断一段源码的规则。
import { checkSource } from '../../scripts/check-tokens.mjs'

const why = (path: string, text: string) => checkSource(path, text).map(v => v.why)

const FIELD = '输入类控件只有两种：弹窗和表单里不写 variant，页面上写 variant="ghost"'
const BUTTON = '次要按钮一律 variant="ghost"，不用描边和灰底'

describe('输入框两种场合', () => {
  it('不写 variant 和写 ghost 都行', () => {
    expect(why('pages/items.vue', '<UInput v-model="q" variant="ghost" />')).toEqual([])
    expect(why('pages/items.vue', '<UInput v-model="q" />')).toEqual([])
  })

  it('别的 variant 都拦，跨行写的、动态写的也拦', () => {
    expect(why('components/A.vue', '<USelect\n  v-model="x"\n  variant="soft"\n  :items="a"\n/>')).toContain(FIELD)
    expect(why('components/A.vue', '<UInput @change="v => save(v)" variant="outline" />')).toContain(FIELD)
    expect(why('components/A.vue', '<UTextarea v-model="x" variant="none" />')).toContain(FIELD)
    expect(why('components/A.vue', '<UInput v-model="x" :variant="kind" />')).toContain(FIELD)
  })

  it('列表行里直接改名的输入框没有底、贴左，可以用 none', () => {
    expect(why('pages/options.vue', '<UInput v-model="o.name" variant="none" :ui="{ base: `px-0 ${x}` }" />')).toEqual([])
  })

  it('写明理由的组合控件可以豁免（外面那层才是输入框）', () => {
    expect(why('components/AiPanel.vue', '<!-- one-input-exempt: 指令框外面那张纸就是输入框 -->\n<div>\n  <UTextarea v-model="t" variant="none" />')).toEqual([])
    expect(why('components/AiPanel.vue', '<!-- one-input-exempt: -->\n<UTextarea v-model="t" variant="none" />')).toContain(FIELD)
  })

  it('次要按钮只有 ghost，描边和灰底都拦', () => {
    expect(why('components/A.vue', '<UButton variant="ghost" />')).toEqual([])
    expect(why('components/A.vue', '<UButton :variant="a ? \'ghost\' : \'solid\'" />')).toEqual([])
    expect(why('components/A.vue', '<UButton @click="() => go()" variant="outline" />')).toContain(BUTTON)
    expect(why('components/A.vue', '<UButton :variant="a ? \'solid\' : \'outline\'" />')).toContain(BUTTON)
    expect(why('components/A.vue', '<UButton variant="soft" />')).toContain(BUTTON)
  })

  it('不用浏览器原生的钟点框（按系统语言会显示成 02:45 PM）', () => {
    expect(why('pages/bookings.vue', '<UInput v-model="t" type="time" />')).toContain('钟点用 TimeInput，不用原生 type="time"')
  })
})

describe('宽度只有三档', () => {
  it('不再有 wide', () => {
    expect(why('pages/reports/business.vue', 'definePageMeta({ title: \'营业报表\', width: \'wide\' })')).toContain('宽度只有三档：铺满，或 width: \'table\'、\'narrow\'')
  })

  it('页面不自己定宽度', () => {
    expect(why('pages/index.vue', '<div class="mx-auto w-full max-w-[1100px]">')).toContain('页面不自己定宽度，用 definePageMeta 的 width')
    expect(why('pages/staff/[id].vue', '<div class="mt-8 max-w-3xl">')).toContain('页面不自己定宽度，用 definePageMeta 的 width')
  })

  it('一张纸的页面（登录、无权限）和组件里的弹层不管', () => {
    expect(why('pages/login.vue', '<div class="mx-auto w-full max-w-sm">')).toEqual([])
    expect(why('components/Receipt.vue', '<div class="mx-auto max-w-xs">')).toEqual([])
  })
})

describe('全站一种空状态', () => {
  it('手写的「还没有……」灰字改用 EmptyState', () => {
    expect(why('pages/inbox.vue', '<p v-else class="mt-3 text-sm text-muted">还没有处理过的草稿。</p>')).toContain('空状态用 EmptyState')
    expect(why('components/A.vue', '<p v-if="!rows.length" class="px-3 py-2 text-sm text-muted">本月还没有提成</p>')).toContain('空状态用 EmptyState')
    expect(why('components/A.vue', '<div v-if="!cols.length" class="p-6 text-sm text-muted">没有可在职员工</div>')).toContain('空状态用 EmptyState')
    expect(why('components/A.vue', '<p v-if="!logs.length" class="text-muted">暂无修改记录</p>')).toContain('空状态用 EmptyState')
    expect(why('components/A.vue', '<p v-else-if="!items.length" class="px-2 text-muted">{{ q ? \'没有找到\' : \'还没有对话\' }}</p>')).toContain('空状态用 EmptyState')
    expect(why('components/A.vue', '<p :class="x => x > 1" class="text-muted">还没有卡</p>')).toContain('空状态用 EmptyState')
    expect(why('pages/a.vue', '<UTable :data="rows">\n  <template #empty>还没有班次</template>\n</UTable>')).toContain('空插槽用 EmptyState')
    expect(why('pages/a.vue', '<USelectMenu>\n  <template v-slot:empty="{ searchTerm }">没有找到</template>\n</USelectMenu>')).toContain('空插槽用 EmptyState')
    expect(why('pages/a.vue', '<template\n  v-if="ready"\n  #empty\n>没有找到</template>')).toContain('空插槽用 EmptyState')
    expect(why('pages/a.vue', '<!-- empty-state-exempt: 下拉里的一句提示 -->\n<template #empty>先选门店</template>')).toEqual([])
    expect(why('pages/a.vue', '<template #empty><EmptyState title="还没有班次" /></template>')).toEqual([])
  })

  it('写了理由的一行状态不拦，理由不能空', () => {
    expect(why('components/HomeNext.vue', '<!-- empty-state-exempt: 时间轴上的一行，不是列表空了 -->\n<li>\n  <span class="body text-sm text-muted">两小时内没有预约</span>')).toEqual([])
    expect(why('components/HomeNext.vue', '<!-- empty-state-exempt: -->\n<span class="text-muted">没有预约</span>')).toContain('空状态用 EmptyState')
  })

  it('不是空状态的灰字不拦', () => {
    expect(why('components/A.vue', '<p class="text-meta text-muted">撤了不能恢复</p>')).toEqual([])
  })
})

describe('原有档位', () => {
  it('档外字号照旧拦', () => {
    expect(why('components/A.vue', '<p class="text-lg">x</p>')).toContain('字号不在档位里（xs meta sm base lead figure title item name amount）')
  })

  it('间距只放行固定档位，档外数字、大半档和任意像素都拦', () => {
    const msg = '间距不在固定档位里（微调 0/0.5/1/1.5/2/2.5/3，组内 4/5/6，区块 8/10/12/16/18）'
    expect(why('components/A.vue', '<div class="mt-0.5 gap-1.5 px-3 py-6 space-y-12 gap-x-18 -mx-3 px-(--gutter)">x</div>')).toEqual([])
    expect(why('components/A.vue', '<div class="pt-7">x</div>')).toContain(msg)
    expect(why('components/A.vue', '<div class="space-y-11">x</div>')).toContain(msg)
    expect(why('components/A.vue', '<div class="gap-y-20!">x</div>')).toContain(msg)
    expect(why('components/A.vue', '<div class="py-3.5">x</div>')).toContain(msg)
    expect(why('components/A.vue', '<div class="mt-[13px]">x</div>')).toContain(msg)
  })
})

describe('颜色令牌守门', () => {
  it('components/ 和 pages/ 里拦裸色值和默认色板/纯黑', () => {
    expect(why('components/SpotArt.vue', '<path fill="#fff" />')).toContain('不写裸色值，用 DESIGN.md 颜色令牌（如 var(--color-*)）')
    expect(why('pages/items.vue', '<div class="bg-[#f4f4f2]">x</div>')).toContain('不写裸色值，用 DESIGN.md 颜色令牌（如 var(--color-*)）')
    expect(why('components/A.vue', '<span class="text-red-500 bg-gray-100 border-zinc-300">x</span>')).toHaveLength(3)
    expect(why('components/Receipt.vue', '<div class="text-black border-black">x</div>')).toHaveLength(2)
  })

  it('语义令牌、注释里的工单号和带理由的豁免放行', () => {
    expect(why('components/SpotArt.vue', '<path fill="var(--color-page)" />')).toEqual([])
    expect(why('components/Receipt.vue', '<div class="bg-white text-default border-inverted">x</div>')).toEqual([])
    expect(why('pages/cashier.vue', 'const ok = true // 工单 #616')).toEqual([])
    expect(why('components/Receipt.vue', '/* color-token-exempt: 热敏打印强制纯黑 */\n.receipt-paper { color: #000 !important; }')).toEqual([])
    expect(why('components/Receipt.vue', '/* color-token-exempt: */\n.receipt-paper { color: #000 !important; }')).toContain('不写裸色值，用 DESIGN.md 颜色令牌（如 var(--color-*)）')
  })

  it('main.css 等令牌定义文件不归这条管', () => {
    expect(why('assets/css/main.css', '--color-ink: #2c2c2b;')).toEqual([])
  })
})

describe('SVG 填色', () => {
  it('没有样式的 fill- / stroke- 类拦下，写成变量或真有的类放行', () => {
    expect(why('components/A.vue', '<rect class="fill-elevated" />')).toContain('这个类没有样式、会画成纯黑，写成 fill-(--ui-bg-elevated) 这样的变量')
    expect(why('components/A.vue', '<path class="stroke-muted" />')).toHaveLength(1)
    expect(why('components/A.vue', '<rect class="fill-(--ui-bg-elevated)" /><path class="fill-page" />')).toEqual([])
  })
})

describe('统一写法', () => {
  it('分隔线、选中底色只留一个名字', () => {
    expect(why('components/A.vue', '<div class="border-b border-default">x</div>')).toContain('分隔线只写 border-line、divide-line')
    expect(why('components/A.vue', '<ul class="divide-y divide-default" />')).toContain('分隔线只写 border-line、divide-line')
    expect(why('utils/a.ts', 'const late = \'超时未到\'')).toHaveLength(1)
    expect(why('utils/a.ts', 'const over = \'超时 12 分钟\'')).toEqual([])
    expect(why('components/A.vue', '<div class="bg-selected" />')).toContain('选中底色只有 bg-picked')
    expect(why('components/A.vue', '<div class="hover:bg-(--color-row-hover)" />')).toHaveLength(1)
    expect(why('components/A.vue', '<div class="border-b border-line text-default bg-picked hover:bg-row-hover" />')).toEqual([])
  })

  it('分区标题没有 24 号那一档', () => {
    expect(why('pages/bookings.vue', '<h2 class="text-section font-semibold">轮牌</h2>')).toHaveLength(1)
    expect(why('pages/bookings.vue', '<h2 class="text-lead font-semibold">轮牌</h2>')).toEqual([])
  })

  it('状态字不画底', () => {
    expect(why('components/A.vue', '<span class="tag shrink-0 bg-tag-red">紧急</span>')).toContain('状态字不画底：平常只写 tag，要处理的加 tag-notice，急的加 tag-urgent')
    expect(why('components/A.vue', '<span class="tag shrink-0 tag-urgent">紧急</span>')).toEqual([])
  })

  it('「展开全部」只在 ShowAll 里写，注释不管', () => {
    const show = '「展开全部 N 个」用 ShowAll'
    expect(why('components/A.vue', '<button class="unfold">展开全部</button>')).toContain(show)
    expect(why('components/A.vue', '<button class="unfold">{{ all ? \'收起\' : `展开全部 ${n} 单` }}</button>')).toContain(show)
    expect(why('components/A.vue', '<!-- 展开全部员工 -->\n<ShowAll v-model="all" :total="9" :short="3" unit="位" />')).toEqual([])
    expect(why('components/ShowAll.vue', '<button>{{ `展开全部 ${total} ${unit}` }}</button>')).toEqual([])
  })

  it('切换视图用 ViewTabs；单个开关按钮不管', () => {
    expect(why('components/A.vue', '<button v-for="v in views" :key="v" type="button" class="tap-area" :aria-pressed="v === view">{{ v }}</button>')).toContain('切换视图用 ViewTabs，标题旁边的加 small')
    expect(why('pages/login.vue', '<button type="button" class="tap-area" :aria-pressed="plain" />')).toEqual([])
  })

  it('空状态不带句号', () => {
    expect(why('components/A.vue', '<EmptyState v-if="!n" title="本月暂无考勤记录。" />')).toContain('空状态不带句号')
    expect(why('components/A.vue', '<EmptyState v-if="!n" title="本月暂无考勤记录" />')).toEqual([])
  })
})
