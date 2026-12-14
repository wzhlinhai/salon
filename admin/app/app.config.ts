// 控件高两档（DESIGN.md「档位」）：xs、sm 紧凑 28，md、lg、xl 常规 36。电脑上用鼠标点，36 够了；收银、开单这类站着点的地方在平板上
// 由 main.css 的 pointer: coarse 撑到 44，不靠在电脑上也画成 44（2026-12-12 店主嫌按钮大，把前台档并进常规档）。
// 按钮的 md、lg、xl 完全一样；输入框和下拉的 lg、xl 只是字大一号（text-base），高度一样，同一行里的按钮和输入框等高。按钮和下拉用 min-h，内容折行时能撑高；输入框单行，直接定高。
const compact = 'min-h-7 py-0.5 px-2 text-meta gap-1'
const regular = 'min-h-9 py-1 px-3 text-sm gap-2'
const sizes = { xs: { base: compact }, sm: { base: compact }, md: { base: regular }, lg: { base: regular }, xl: { base: regular } }
const fieldSizes = {
  xs: { base: 'h-7 py-0 px-2 text-meta gap-1' },
  sm: { base: 'h-7 py-0 px-2 text-meta gap-1' },
  md: { base: 'h-9 py-0 px-3 text-sm gap-2' },
  lg: { base: 'h-9 py-0 px-3 text-base gap-2' },
  xl: { base: 'h-9 py-0 px-3 text-base gap-2' }
}
const pickerSizes = {
  xs: { base: 'min-h-7 py-0.5 px-2 text-meta gap-1' },
  sm: { base: 'min-h-7 py-0.5 px-2 text-meta gap-1' },
  md: { base: 'min-h-9 py-1 px-3 text-sm gap-2' },
  lg: { base: 'min-h-9 py-1 px-3 text-base gap-2' },
  xl: { base: 'min-h-9 py-1 px-3 text-base gap-2' }
}

const numberSizes = Object.fromEntries(Object.entries(fieldSizes).map(([k, v]) => [k, v.base]))
// 只放图标的方形按钮：宽高相等，跟着三档走。
const squares = [
  { size: ['xs', 'sm'], square: true, class: 'size-7 min-h-0 p-0 justify-center' },
  { size: ['md', 'lg', 'xl'], square: true, class: 'size-9 min-h-0 p-0 justify-center' }
]

const focusRing = { color: 'primary' as const, variant: ['outline' as const, 'subtle' as const], class: 'outline-primary/10 focus-visible:outline-2' }

// 输入类控件（温润）：不画框，填一层暖灰；悬停深一点，聚焦变白、描一道墨线（focusRing 再加一圈淡光晕）。
// 报错时 Nuxt UI 把 color 换成 error，描线跟着变红，平时不红。
const filled = 'text-highlighted bg-field ring ring-inset ring-transparent hover:bg-elevated focus-visible:bg-default focus-within:bg-default disabled:bg-field'
const filledField = { variants: { variant: { outline: filled } } }
// 下拉按钮在弹窗打开时会被脚本聚焦（:focus 但不一定 :focus-visible）：不用 focus-within 变白，只在真正打开菜单或键盘聚焦时变白描线，避免贴在白纸弹窗上隐形。
const filledSelect = 'text-highlighted bg-field ring ring-inset ring-transparent hover:bg-elevated focus-visible:bg-default data-[state=open]:bg-default data-[state=open]:ring-primary disabled:bg-field'
const filledSelectField = { variants: { variant: { outline: filledSelect } } }

export default defineAppConfig({
  ui: {
    // 让 tailwind-merge 认得本站的档位类名（main.css 的 @theme），否则 text-meta 会被当成文字颜色，
    // 和组件默认的 text-xs、rounded-lg、shadow-lg 并存，谁赢看字母序。
    tv: {
      twMergeConfig: {
        extend: {
          classGroups: {
            'font-size': [{ text: ['meta', 'figure', 'title'] }],
            'shadow': [{ shadow: ['line', 'paper', 'lift'] }],
            'rounded': [{ rounded: ['card', 'sheet', 'tick', 'bubble'] }]
          }
        }
      }
    },
    colors: {
      // 主色实际是墨色，由 main.css 的 --ui-primary 定；这里的色板只是占位，和 ai 一样写 neutral。
      primary: 'neutral',
      neutral: 'stone',
      ai: 'neutral',
      success: 'green',
      warning: 'amber',
      error: 'red',
      info: 'sky'
    },
    // 全站表格照 Notion 表格视图（DESIGN.md「Notion 实测值」）：不包白卡，直接放在页面上；表头 14px 常规灰字、高 36，
    // 行高约 37、左右内边距 8；横线竖线同一种细线，表头上方不画线；有数据的行悬停变浅（空状态那一行只有一格，不变）。
    table: {
      slots: {
        th: 'h-9 px-2 py-0 text-sm font-normal text-muted [&:not(:last-child)]:border-e [&:not(:last-child)]:border-default',
        td: 'h-[37px] px-2 py-2 text-sm text-default [&:not(:last-child)]:border-e [&:not(:last-child)]:border-default',
        tbody: 'border-b border-default [&>tr:has(td+td)]:hover:bg-hover [&>tr]:data-[selectable=true]:hover:bg-hover [&>tr]:data-[selectable=true]:cursor-pointer',
        separator: 'bg-(--ui-border)',
        empty: 'text-center text-sm text-muted border-e-0',
        loading: 'p-0'
      }
    },
    // 分页照 Notion 的视图页签：14px 中等字重灰字，选中的换深色字加灰底胶囊，没有下划线。
    tabs: {
      variants: {
        variant: {
          link: {
            list: 'gap-0.5 border-0',
            indicator: 'hidden',
            trigger: 'min-h-8 py-1 rounded-full font-medium text-muted hover:bg-hover hover:text-default data-[state=active]:bg-selected data-[state=active]:text-default'
          }
        }
      },
      // 横排 link 自带一条底线（组合变体），Notion 的视图页签下面没有线。
      compoundVariants: [{ orientation: 'horizontal', variant: 'link', class: { list: 'border-b-0 mb-0' } }]
    },
    // 弹窗（温润，DESIGN.md「弹窗」）：一张拿起来的大纸，18 圆角、四边留 28；宋体标题 20，标题栏和按钮栏不画线，靠留白分开；
    // 关闭是右上角一颗灰色小圆钮。控件和按钮与页面同一档，不另放大。
    // 默认宽 480，项目多的弹窗在页面上写 :ui="{ content: 'sm:max-w-[600px]' }"。
    modal: {
      slots: {
        content: 'divide-y-0 sm:max-w-[480px]',
        header: 'min-h-0 px-7 pt-7 pb-0 sm:px-7',
        title: 'font-serif text-figure font-semibold text-highlighted',
        description: 'mt-1 text-meta text-muted',
        body: 'px-7 py-5 sm:px-7 sm:py-5',
        footer: 'justify-end gap-2 px-7 pt-2 pb-6 sm:px-7',
        close: 'top-6 end-6 size-7 min-h-0 p-0 justify-center rounded-full bg-elevated text-muted hover:bg-accented hover:text-default focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-primary'
      },
      variants: {
        // 进场 220ms 减速落定，出场 150ms 加速离开（main.css 的 --ease-enter、--ease-exit）。
        transition: {
          true: {
            overlay: 'data-[state=open]:animate-[fade-in_220ms_var(--ease-enter)] data-[state=closed]:animate-[fade-out_150ms_var(--ease-exit)] motion-reduce:data-[state=open]:animate-[fade-in_120ms_ease-out] motion-reduce:data-[state=closed]:animate-[fade-out_100ms_ease-in]',
            content: 'data-[state=open]:animate-[scale-in_220ms_var(--ease-enter)] data-[state=closed]:animate-[scale-out_150ms_var(--ease-exit)] motion-reduce:data-[state=open]:animate-[fade-in_120ms_ease-out] motion-reduce:data-[state=closed]:animate-[fade-out_100ms_ease-in]'
          }
        },
        // 后面压一层淡墨（样稿 19、21 的 rgba(15,15,15,.32)），不用 Nuxt UI 默认的乳白雾。
        overlay: {
          true: { overlay: 'bg-scrim' }
        },
        fullscreen: {
          false: { content: 'rounded-sheet shadow-lift ring-0' }
        }
      }
    },
    // 表单字段照 Notion 的属性名：标签在上方，14px 灰字；说明和报错在下方 13px 小字；控件铺满一栏（main.css 的 .field-fill）。
    formField: {
      slots: {
        label: 'text-sm font-normal text-muted',
        container: 'field-fill mt-1',
        description: 'text-meta text-muted',
        help: 'mt-2 text-meta text-muted',
        error: 'mt-2 text-meta'
      }
    },
    // 侧滑面板（样稿 22）：一张拿起来的白纸，标题和正文之间不画线，后面的页面不变暗、能接着点别的行；按钮栏上方一道细线。
    slideover: {
      slots: {
        // 后面不变暗（样稿 22）：遮罩还在，点空白处关掉，只是透明。
        overlay: 'bg-transparent',
        // 标题和正文之间不画线，只有按钮栏上方一道（样稿 22）。
        content: 'divide-y-0 sm:ring-0 sm:shadow-lift',
        header: 'min-h-0 px-6 pt-6 pb-0 sm:px-6',
        title: 'font-serif text-figure font-semibold text-highlighted',
        description: 'mt-1 text-sm text-muted',
        body: 'px-6 py-5 sm:px-6 sm:py-5',
        footer: 'justify-end gap-2 border-t border-default px-6 py-3 sm:px-6'
      },
      // 样稿 22 的侧滑宽 480，和弹窗默认宽一样。
      variants: {
        side: {
          right: { content: 'sm:max-w-[480px]' }
        }
      }
    },
    // 菜单和弹出层（样稿 23）：白纸、拿起来的阴影、卡片圆角，分组之间一道细线；危险项红字放最后一组（各处 items 自己排）。
    // 内边距 8（样稿 .menu padding:8px）：菜单项 6 的圆角加 8 的边，和外面 12 的卡片圆角差不多同心。
    // 温润：菜单项高 36、左右 12，分组名是 12px 灰字（不加粗）。
    dropdownMenu: {
      slots: {
        // 菜单最高约 11 行，长名单在菜单里滚动，不铺满整屏。
        content: 'rounded-card ring-0 shadow-lift p-2 max-h-[min(var(--reka-dropdown-menu-content-available-height),26rem)]',
        group: 'p-0',
        label: 'font-normal text-muted'
      },
      variants: {
        size: {
          md: { label: 'px-3 pt-2 pb-1 text-xs gap-2', item: 'px-3 py-2 text-sm gap-2', itemLeadingIcon: 'size-4', itemTrailingIcon: 'size-4' }
        }
      }
    },
    popover: {
      slots: { content: 'rounded-card ring-0 shadow-lift' }
    },
    // 勾选框（温润）：暖灰实心小方块，5 圆角，补一道淡暖内描边防亮灯下隐形，勾上变墨色；旁边的字常规字重，不加粗。
    checkbox: {
      slots: {
        base: 'rounded-tick ring-0 bg-accented shadow-[inset_0_0_0_1px_rgba(44,44,43,0.28)]',
        label: 'font-normal text-default'
      }
    },
    // 开关（温润）：关着是暖灰槽，开了是墨色；手柄是平放的纸（shadow-paper），不用默认的大黑影；旁边的字常规字重。
    switch: {
      slots: {
        thumb: 'shadow-paper',
        label: 'font-normal text-default'
      },
      defaultVariants: { color: 'neutral' }
    },
    // 单选（温润，样稿 C 的分段选择器）：暖灰底槽，选中的一段变白、浮起一点；没有小圆点。
    // 没选中的字用 text-toned：底槽是 bg-accented，text-muted 在上面只有 4.22:1，不够 AA。
    // 全站的单选都是两三个短选项横排，一律用这一种；圆点留给以后真有长列表的地方（写 variant="list"）。
    radioGroup: {
      slots: { label: 'font-normal text-current' },
      variants: {
        variant: {
          card: {
            fieldset: 'w-fit gap-0 rounded-sheet bg-accented p-1',
            item: 'min-h-7 py-0.5 cursor-pointer items-center rounded-full border-0 px-4 text-toned hover:text-default has-data-[state=checked]:bg-default has-data-[state=checked]:text-highlighted has-data-[state=checked]:shadow-line has-focus-visible:outline-2 has-focus-visible:outline-primary'
          }
        }
      },
      // 真的单选按钮铺满整段、透明：点胶囊任何地方都能选（默认藏成 1px，只有点到字上才算）。
      compoundVariants: [
        { variant: 'card', indicator: 'hidden', class: { item: 'relative has-data-[state=checked]:bg-default', base: 'not-sr-only absolute inset-0 size-auto cursor-pointer rounded-full opacity-0' } }
      ],
      defaultVariants: { variant: 'card', indicator: 'hidden', color: 'neutral' }
    },
    // 警示框（温润）：浅色块底、深色字，不描边；出错用浅红、提醒用浅黄，和提示条、标签同一套色块。
    alert: {
      slots: { root: 'rounded-card px-4 py-3', title: 'font-normal' },
      compoundVariants: [
        { variant: 'subtle', color: 'error', class: { root: 'bg-tag-red text-highlighted ring-0' } },
        { variant: 'subtle', color: 'warning', class: { root: 'bg-tag-yellow text-highlighted ring-0' } }
      ]
    },
    // 提示条（样稿 25）：墨色底白字一行，做完了说一声；出错是浅红底黑字，说清哪里不行。
    // 照 Notion 的提示：矮矮一条、按字数收窄居中，不带关闭叉和进度条；同时只留一条，新的顶掉旧的（app.vue 的 toaster 设置）。
    toast: {
      slots: {
        root: 'bg-inverted ring-0 shadow-lift rounded-full px-5 py-2 items-center w-fit max-w-full mx-auto',
        wrapper: 'w-auto flex-initial',
        title: 'text-inverted font-normal',
        description: 'text-inverted/70',
        close: 'hidden',
        // 「撤销」「记配方」这类操作按钮在深底上要反白，默认的灰字看不清。
        actions: '[&_button]:text-inverted [&_button:hover]:text-inverted/80 [&_button]:underline [&_button]:underline-offset-2'
      },
      variants: {
        color: {
          primary: { icon: 'text-inverted' },
          neutral: { icon: 'text-inverted' },
          error: { root: 'bg-tag-red', title: 'text-highlighted', description: 'text-toned', actions: '[&_button]:text-highlighted [&_button:hover]:text-default' }
        }
      }
    },
    // 禁用的实心按钮用极浅底（bg-hover）配淡灰字、70% 不透明度与禁用光标，和旁边可点的暖灰次要按钮（bg-elevated）一眼区分。
    // 描边按钮照 Notion 的次要按钮：白底深色字、一圈淡灰框，不出现主色框和主色字（没写 color 时默认是 primary）。
    // 实心主按钮（墨色）照 Notion 按钮的做法：一道内描边加 1px 阴影，看着压得住。
    // 行内的删除类文字按钮（去掉、撤销、删除）平时是灰字，悬停才变红，免得列表里一排红字。
    button: {
      variants: { size: sizes },
      compoundVariants: [
        ...squares,
        // 按钮和输入框同一个 6 圆角（2026-12-12 店主嫌胶囊又大又重，改回小圆角，照 Linear、Notion）；有底的左右多留一点；
        // 次要按钮（描边）换成暖灰实心，不画框。纯文字按钮（ghost、link）不变。
        // 按下时轻轻一沉（缩到 98%），松手回弹；只动 transform，不影响布局。
        { variant: ['solid', 'outline', 'soft', 'subtle'], class: 'rounded-md transition-[transform,background-color] duration-100 active:scale-[0.98] motion-reduce:active:scale-100' },
        { variant: ['solid', 'outline', 'soft', 'subtle'], square: false, size: ['md', 'lg', 'xl'], class: 'px-4' },
        { color: ['primary', 'neutral'], variant: 'outline', class: 'bg-elevated text-default ring-0 hover:bg-accented active:bg-accented disabled:bg-elevated aria-disabled:bg-elevated' },
        { color: 'primary', variant: 'solid', class: 'shadow-[inset_0_0_0_1px_var(--color-line)]' },
        { color: 'error', variant: 'ghost', class: 'text-muted hover:bg-hover hover:text-error active:bg-hover' },
        { color: 'primary', variant: 'solid', class: 'disabled:bg-hover disabled:text-dimmed disabled:opacity-70 disabled:cursor-not-allowed disabled:active:scale-100 aria-disabled:bg-hover aria-disabled:text-dimmed aria-disabled:opacity-70 aria-disabled:cursor-not-allowed aria-disabled:active:scale-100' },
        { color: 'ai', variant: 'solid', class: 'disabled:bg-hover disabled:text-dimmed disabled:opacity-70 disabled:cursor-not-allowed disabled:active:scale-100 aria-disabled:bg-hover aria-disabled:text-dimmed aria-disabled:opacity-70 aria-disabled:cursor-not-allowed aria-disabled:active:scale-100' }
      ]
    },
    // 输入类控件聚焦时照 Notion：细墨线加一圈很淡的光晕。Nuxt UI 默认是 3px 的主色光晕，主色是墨色，看着像一圈粗黑框。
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
    select: { variants: { size: pickerSizes, ...filledSelectField.variants }, compoundVariants: [focusRing] },
    selectMenu: { variants: { size: pickerSizes, ...filledSelectField.variants }, compoundVariants: [focusRing] },
    inputNumber: { variants: { size: numberSizes, ...filledField.variants }, compoundVariants: [focusRing] },
    inputMenu: { variants: { size: pickerSizes, ...filledField.variants }, compoundVariants: [focusRing] },
    card: {
      slots: {
        root: 'rounded-card'
      }
    }
  }
})
