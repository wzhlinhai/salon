// 控件高两档（DESIGN.md「档位」）：xs、sm 紧凑 28，md、lg、xl 常规 32。电脑上用鼠标点，32 够了；收银、开单这类站着点的地方在平板上
// 由 main.css 的 pointer: coarse 撑到 44，不靠在电脑上也画成 44。
// 跳转用的按钮渲染成 <a>，main.css 那条只管 <button>，所以按钮这里自己也写上触屏 44。
// 按钮的 md、lg、xl 完全一样；输入框和下拉的 lg、xl 只是字大一号（text-base），高度一样，同一行里的按钮和输入框等高。按钮和下拉用 min-h，内容折行时能撑高；输入框单行，直接定高。
const compact = 'min-h-7 pointer-coarse:min-h-11 py-0.5 px-2.5 text-meta gap-1'
const regular = 'min-h-8 pointer-coarse:min-h-11 py-1 px-3 text-sm gap-2'
const sizes = { xs: { base: compact }, sm: { base: compact }, md: { base: regular }, lg: { base: regular }, xl: { base: regular } }
const fieldSizes = {
  xs: { base: 'h-7 py-0 px-2 text-meta gap-1' },
  sm: { base: 'h-7 py-0 px-2 text-meta gap-1' },
  md: { base: 'h-8 py-0 px-3 text-sm gap-2' },
  lg: { base: 'h-8 py-0 px-3 text-base gap-2' },
  xl: { base: 'h-8 py-0 px-3 text-base gap-2' }
}
const pickerSizes = {
  xs: { base: 'min-h-7 py-0.5 px-2 text-meta gap-1' },
  sm: { base: 'min-h-7 py-0.5 px-2 text-meta gap-1' },
  md: { base: 'min-h-8 py-1 px-3 text-sm gap-2' },
  lg: { base: 'min-h-8 py-1 px-3 text-sm gap-2' },
  xl: { base: 'min-h-8 py-1 px-3 text-sm gap-2' }
}

const numberSizes = Object.fromEntries(Object.entries(fieldSizes).map(([k, v]) => [k, v.base]))
// 只放图标的方形按钮：宽高相等，跟着三档走。
const squares = [
  { size: ['xs', 'sm'], square: true, class: 'size-7 min-h-0 pointer-coarse:min-w-11 p-0 justify-center' },
  { size: ['md', 'lg', 'xl'], square: true, class: 'size-8 min-h-0 pointer-coarse:min-w-11 p-0 justify-center' }
]

const focusRing = { color: 'primary' as const, variant: ['outline' as const, 'subtle' as const, 'ghost' as const], class: 'outline-none focus-visible:outline-none focus-visible:ring-primary' }

// 输入类控件：白底加一圈浅灰细线，和次按钮同一种线，悬停出一点浅底；聚焦换成墨线。
// 报错时 Nuxt UI 把 color 换成 error，描线跟着变红，平时不红。
// ghost 给页面上的搜索、月份、筛选和表格、清单里就地改的格子（DESIGN.md 输入框）：平时只有字，移上去出浅底，点进去才出框；触屏没有悬停，一直留浅底。
const outline = 'ring ring-inset ring-(--ui-border-input)'
const filled = 'text-highlighted bg-field ring ring-inset ring-(--ui-border-input) hover:not-focus:not-disabled:bg-row-hover disabled:bg-fill disabled:text-dimmed'
const bare = 'text-highlighted bg-transparent ring ring-inset ring-transparent pointer-coarse:bg-hover hover:not-focus:not-disabled:bg-hover'
const filledField = { variants: { variant: { outline: filled, ghost: `${bare} focus:bg-field` } } }
// 下拉按钮在弹窗打开时会被脚本聚焦（:focus 但不一定 :focus-visible）：不用 focus-within 变白，只在真正打开菜单或键盘聚焦时变白描线，避免贴在白纸弹窗上隐形。
const filledSelect = 'text-highlighted bg-field ring ring-inset ring-(--ui-border-input) hover:not-disabled:bg-row-hover data-[state=open]:bg-row-hover disabled:bg-fill disabled:text-dimmed'
// 下拉点开后框本身变成竖向列表，和「更多」（MoreMenu）同一种面：白底细边，盖在原来的框上，移上去的那项出浅底。位置和展开动作在 main.css 的 .choice-list。
const listSlots = {
  content: 'choice-list rounded-card bg-page ring-0 shadow-lift data-[state=open]:animate-none data-[state=closed]:animate-none',
  item: 'min-h-8 items-center px-3 py-1 text-sm before:rounded-md data-highlighted:not-data-disabled:before:bg-hover'
}
const filledSelectField = { variants: { variant: { outline: filledSelect, ghost: `${bare} focus:bg-transparent data-[state=open]:bg-field` } } }

export default defineAppConfig({
  ui: {
    // 让 tailwind-merge 认得本站的档位类名（main.css 的 @theme），否则 text-meta 会被当成文字颜色，
    // 和组件默认的 text-xs、rounded-lg、shadow-lg 并存，谁赢看字母序。
    tv: {
      twMergeConfig: {
        extend: {
          classGroups: {
            'font-size': [{ text: ['meta', 'figure', 'lead', 'title', 'section', 'item', 'name', 'amount', 'poster'] }],
            'shadow': [{ shadow: ['line', 'paper', 'lift', 'sheet', 'picked', 'dock'] }],
            'rounded': [{ rounded: ['card', 'sheet', 'photo', 'tick', 'bubble'] }]
          }
        }
      }
    },
    colors: {
      // 主色实际是墨色，由 main.css 的 --ui-primary 定；这里的色板只是占位，和 ai 一样写 neutral。
      primary: 'neutral',
      neutral: 'zinc',
      ai: 'neutral',
      success: 'green',
      warning: 'amber',
      error: 'red',
      info: 'sky'
    },
    // 全站表格不包白卡，直接放在页面上；表头 14px 常规灰字、高 36，
    // 行高约 37、左右内边距 8；横线竖线同一种细线，表头上方不画线；有数据的行悬停变浅（空状态那一行只有一格，不变）。
    table: {
      slots: {
        root: '-mx-2',
        th: 'h-9 px-2 py-0 text-meta font-medium text-muted',
        td: 'h-10 px-2 py-2 text-sm text-default',
        tbody: '[&>tr:has(td+td)]:hover:bg-row-hover [&>tr]:data-[selectable=true]:hover:bg-row-hover [&>tr]:data-[selectable=true]:cursor-pointer',
        separator: 'bg-(--ui-border)',
        empty: 'text-center text-sm text-muted border-e-0',
        loading: 'p-0'
      }
    },
    // 页签和 ViewTabs 一个样：只有字，选中的墨色，不画底也没有下划线。
    tabs: {
      variants: {
        variant: {
          link: {
            list: 'gap-5 border-0 p-0',
            indicator: 'hidden',
            trigger: 'min-h-8 px-0 py-1 rounded-md font-normal text-muted hover:text-default data-[state=active]:font-medium data-[state=active]:text-highlighted'
          }
        }
      },
      // 横排 link 自带一条底线（组合变体），这里不要。
      compoundVariants: [
        { orientation: 'horizontal', variant: 'link', class: { list: 'border-b-0 mb-0' } }
      ]
    },
    // 弹窗：16 圆角、四边留 24；标题 18，标题栏和按钮栏不画线，靠留白分开；
    // 关闭是右上角一颗灰色小方钮。控件和按钮与页面同一档，不另放大。
    // 默认宽 440，项目多的弹窗在页面上写 :ui="{ content: 'sm:max-w-[600px]' }"。
    modal: {
      slots: {
        content: 'divide-y-0 sm:max-w-[440px]',
        header: 'min-h-0 shrink-0 px-6 pt-6 pb-0 sm:px-6',
        title: 'text-lead font-semibold text-highlighted',
        description: 'mt-1 pe-8 text-meta text-muted',
        body: 'px-6 py-5 sm:px-6 sm:py-5',
        footer: 'shrink-0 justify-end gap-2 px-6 pt-2 pb-6 sm:px-6',
        close: 'top-5 end-5 size-7 min-h-0 p-0 justify-center rounded-md text-muted hover:bg-elevated hover:text-default focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-primary'
      },
      variants: {
        // 进场 220ms 减速落定，出场 150ms，一按就动（main.css 的 --ease-enter、--ease-exit）。
        transition: {
          true: {
            overlay: 'data-[state=open]:animate-[fade-in_220ms_var(--ease-enter)] data-[state=closed]:animate-[fade-out_150ms_var(--ease-exit)] motion-reduce:data-[state=open]:animate-[fade-in_120ms_ease-out] motion-reduce:data-[state=closed]:animate-[fade-out_100ms_ease-out]',
            content: 'data-[state=open]:animate-[scale-in_220ms_var(--ease-enter)] data-[state=closed]:animate-[scale-out_150ms_var(--ease-exit)] motion-reduce:data-[state=open]:animate-[fade-in_120ms_ease-out] motion-reduce:data-[state=closed]:animate-[fade-out_100ms_ease-out]'
          }
        },
        // 后面压一层淡墨，不用 Nuxt UI 默认的乳白雾。
        overlay: {
          true: { overlay: 'bg-scrim' }
        },
        fullscreen: {
          false: { content: 'rounded-sheet shadow-sheet ring-0' }
        }
      }
    },
    // 表单字段标签在上方，14px 灰字；说明和报错在下方 13px 小字；控件铺满一栏（main.css 的 .field-fill）。
    formField: {
      slots: {
        label: 'text-sm font-normal text-muted',
        container: 'field-fill mt-1',
        description: 'text-meta text-muted',
        help: 'mt-2 text-meta text-muted',
        error: 'mt-2 text-meta'
      }
    },
    // 侧滑面板：一张拿起来的白纸，标题和正文之间不画线，后面的页面不变暗、能接着点别的行；按钮栏上方一道细线。
    slideover: {
      slots: {
        // 后面不变暗：遮罩还在，点空白处关掉，只是透明。
        overlay: 'bg-transparent',
        // 标题和正文之间不画线，只有按钮栏上方一道。
        content: 'divide-y-0 sm:ring-0 sm:shadow-lift',
        header: 'min-h-0 px-6 pt-6 pb-0 sm:px-6',
        title: 'text-lead font-semibold text-highlighted',
        description: 'mt-1 text-sm text-muted',
        body: 'px-6 py-5 sm:px-6 sm:py-5',
        footer: 'justify-end gap-2 border-t border-line px-6 py-3 sm:px-6'
      },
      // 侧滑宽 480，和弹窗默认宽一样。
      variants: {
        side: {
          right: { content: 'sm:max-w-[480px]' }
        }
      },
      // 和弹窗同一套快慢：进场减速落定，出场更快。
      compoundVariants: [
        { transition: true, side: 'right', class: { content: 'data-[state=open]:animate-[slide-in-from-right_240ms_var(--ease-enter)] data-[state=closed]:animate-[slide-out-to-right_160ms_var(--ease-exit)]' } }
      ]
    },
    // 菜单和弹出层：白底，一圈细线加一层很淡的影，分组之间一道细线；危险项红字放最后一组（各处 items 自己排）。
    // 菜单项高 32、8 圆角，移上去出浅底。
    dropdownMenu: {
      slots: {
        // 菜单最高约 11 行，长名单在菜单里滚动，不铺满整屏。
        content: 'rounded-card bg-page ring-0 shadow-lift p-1 max-h-[min(var(--reka-dropdown-menu-content-available-height),26rem)]',
        group: 'p-0',
        label: 'font-normal text-muted'
      },
      variants: {
        size: {
          md: { label: 'px-3 pt-2 pb-1 text-xs gap-2', item: 'min-h-8 items-center px-3 py-1 text-sm gap-2 before:rounded-md data-highlighted:not-data-disabled:before:bg-hover data-[state=open]:not-data-disabled:before:bg-hover', itemLeadingIcon: 'size-4', itemTrailingIcon: 'size-4' }
        }
      }
    },
    popover: {
      slots: { content: 'rounded-card bg-page ring-0 shadow-lift' }
    },
    // 勾选框：白底小方块，5 圆角，描边和输入框同色，勾上变墨色；旁边的字常规字重，不加粗。
    checkbox: {
      slots: {
        base: 'rounded-tick ring-0 bg-default shadow-[inset_0_0_0_1px_var(--ui-border-field)]',
        label: 'font-normal text-default'
      }
    },
    // 开关：关着是空心槽、灰手柄，开了是墨色槽、白手柄，不只差颜色深浅；旁边的字常规字重。
    switch: {
      slots: {
        base: 'data-[state=unchecked]:bg-page data-[state=unchecked]:shadow-[inset_0_0_0_1px_var(--ui-border-field)] data-[state=unchecked]:border-0 data-[state=unchecked]:p-0.5',
        thumb: 'shadow-none data-[state=unchecked]:bg-(--ui-border-field)',
        label: 'font-normal text-default'
      },
      defaultVariants: { color: 'primary' }
    },
    // 单选：没有底槽，选中的浅灰底，其余只有字、移上去才出浅底；没有小圆点。
    // 全站的单选都是两三个短选项横排，一律用这一种；圆点留给以后真有长列表的地方（写 variant="list"）。
    radioGroup: {
      slots: { label: 'font-normal text-current' },
      variants: {
        variant: {
          card: {
            fieldset: 'w-fit gap-0.5',
            item: 'min-h-8 py-1 cursor-pointer items-center rounded-md border-0 px-3 text-muted transition-colors hover:bg-hover hover:text-default has-data-[state=checked]:bg-picked has-data-[state=checked]:text-picked-text has-focus-visible:outline-2 has-focus-visible:outline-primary'
          }
        }
      },
      // 真的单选按钮铺满整段、透明：点哪一格的任何地方都能选（默认藏成 1px，只有点到字上才算）。
      compoundVariants: [
        { variant: 'card', indicator: 'hidden', class: { item: 'relative has-data-[state=checked]:bg-picked', base: 'not-sr-only absolute inset-0 size-auto cursor-pointer rounded-md opacity-0' } }
      ],
      defaultVariants: { variant: 'card', indicator: 'hidden', color: 'neutral' }
    },
    // 警示框：浅色块底、深色字，不描边；出错用浅红、提醒用浅黄，和提示条、标签同一套色块。
    alert: {
      slots: { root: 'rounded-card px-4 py-3', title: 'font-normal' },
      compoundVariants: [
        { variant: 'subtle', color: 'error', class: { root: 'bg-tag-red text-highlighted ring-0' } },
        { variant: 'subtle', color: 'warning', class: { root: 'bg-tag-yellow text-highlighted ring-0' } }
      ]
    },
    // 提示条浮在底部输入框上面，不盖住它；和输入框同一条中线（app.vue 给左边让出侧栏）。
    toaster: { slots: { viewport: 'bottom-32! sm:bottom-24!' } },
    // 提示条：深底白字一行，做完了说一声；出错是浅红底黑字，说清哪里不行。
    // 矮矮一条、按字数收窄居中，不带关闭叉和进度条；同时只留一条，新的顶掉旧的（app.vue 的 toaster 设置）。
    toast: {
      slots: {
        root: 'bg-inverted ring-0 shadow-none rounded-bubble px-4 py-2 items-center w-fit max-w-full mx-auto',
        wrapper: 'w-auto flex-initial',
        title: 'text-inverted font-normal',
        description: 'text-inverted/70',
        close: 'hidden',
        // 只剩藏起来的关闭叉时这一格不占位置，不然字右边空一截。
        // 「撤销」「记配方」这类操作按钮在深底上要反白，默认的灰字看不清。
        actions: 'has-[>[data-slot=close]:only-child]:hidden [&_button]:text-inverted [&_button:hover]:text-inverted/80 [&_button]:underline [&_button]:underline-offset-2'
      },
      variants: {
        color: {
          primary: { icon: 'text-inverted' },
          neutral: { icon: 'text-inverted' },
          error: { root: 'bg-tag-red', title: 'text-highlighted', description: 'text-toned', actions: '[&_button]:text-highlighted [&_button:hover]:text-default' }
        }
      }
    },
    // 禁用的实心按钮用灰底（bg-fill）配淡灰字与禁用光标，不再减透明度，白底弹窗里也看得见边界，和旁边可点的按钮一眼区分。
    // 其余按钮一律 ghost：白底加一圈浅灰细线，移上去出一点浅底。
    // 实心主按钮是墨色，悬停和按下深一档。
    // 删除类（移除、撤销、拒绝）和其余次要按钮同一个样子，悬停字才变红，免得列表里一排红字。
    button: {
      variants: { size: sizes },
      compoundVariants: [
        ...squares,
        // 按钮 8 圆角，和框同一种线条；次要按钮（ghost）白底细边，只有图标的平时没有底也没有边。
        { variant: ['solid', 'ghost'], class: 'rounded-md transition-[color,background-color,scale] duration-160 ease-[cubic-bezier(0.23,1,0.32,1)] motion-safe:not-disabled:not-aria-disabled:active:scale-97' },
        { color: ['primary', 'neutral'], variant: 'ghost', class: 'text-default hover:bg-fill-hover active:bg-fill-hover' },
        { color: ['primary', 'neutral'], variant: 'ghost', square: false, class: `bg-page hover:bg-row-hover active:bg-fill-hover disabled:bg-page aria-disabled:bg-page ${outline}` },
        { color: 'primary', variant: 'solid', class: 'hover:bg-ink-soft active:bg-ink-soft' },
        { color: 'error', variant: 'ghost', class: 'text-muted hover:bg-fill-hover hover:text-error active:bg-fill-hover' },
        { color: 'error', variant: 'ghost', square: false, class: `bg-page text-default hover:bg-row-hover disabled:bg-page aria-disabled:bg-page ${outline}` },
        { color: 'primary', variant: 'solid', class: 'disabled:bg-fill disabled:text-dimmed disabled:opacity-100 disabled:cursor-not-allowed aria-disabled:bg-fill aria-disabled:text-dimmed aria-disabled:opacity-100 aria-disabled:cursor-not-allowed' },
        { color: 'ai', variant: 'solid', class: 'disabled:bg-fill disabled:text-dimmed disabled:opacity-100 disabled:cursor-not-allowed aria-disabled:bg-fill aria-disabled:text-dimmed aria-disabled:opacity-100 aria-disabled:cursor-not-allowed' }
      ]
    },
    // 输入类控件聚焦时细墨色线加一圈很淡的光晕，不用 Nuxt UI 默认的 3px 粗光晕。
    inputTags: { variants: filledField.variants, compoundVariants: [focusRing] },
    input: { variants: { size: fieldSizes, ...filledField.variants }, compoundVariants: [focusRing] },
    textarea: {
      variants: {
        size: {
          xs: { base: 'px-2 py-1 text-meta gap-1' },
          sm: { base: 'px-2 py-1 text-meta gap-1' },
          md: { base: 'px-3 py-2 text-sm gap-2' },
          lg: { base: 'px-4 py-2 text-base gap-2' },
          xl: { base: 'px-4 py-2 text-base gap-2' }
        },
        ...filledField.variants
      },
      // 多行输入不留右下角的拖拽把手：全站一种输入框，高度由 rows 或 autoresize 定。
      slots: { base: 'resize-none' },
      compoundVariants: [focusRing]
    },
    select: { slots: listSlots, variants: { size: pickerSizes, ...filledSelectField.variants }, compoundVariants: [focusRing] },
    selectMenu: { slots: listSlots, variants: { size: pickerSizes, ...filledSelectField.variants }, compoundVariants: [focusRing] },
    inputNumber: { variants: { size: numberSizes, ...filledField.variants }, compoundVariants: [focusRing] },
    inputMenu: { slots: { ...listSlots, content: 'rounded-card bg-page ring-0 shadow-lift' }, variants: { size: pickerSizes, ...filledField.variants }, compoundVariants: [focusRing] },
    card: {
      slots: {
        root: 'rounded-card'
      }
    }
  }
})
