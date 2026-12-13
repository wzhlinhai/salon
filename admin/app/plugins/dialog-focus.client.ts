// 弹窗、侧滑打开时，焦点进第一个填写项（W3C APG「Modal Dialog」：默认落在第一个可操作的元素上，确认类落在最不危险的那个）。
// reka 默认聚焦内容里第一个可 Tab 的元素，而 Nuxt UI 把关闭钮放在标题栏，排在所有字段前面：不这样改，打开「新建队列」还得先点一下输入框。
// 只在刚打开时挪一次：之后用户自己 Tab 到关闭钮不受影响。没有填写项的弹窗（确认、详情）保持落在关闭钮上，它不做任何改动。
const FIELD = [
  'input:not([type=hidden]):not([type=checkbox]):not([type=radio]):not([disabled]):not([readonly])',
  'textarea:not([disabled]):not([readonly])',
  'button[role=combobox]:not([disabled])'
].join(',')

export default defineNuxtPlugin(() => {
  const seen = new WeakSet<Element>()
  document.addEventListener('focusin', (event) => {
    const target = event.target as HTMLElement | null
    if (!target?.matches('[role="dialog"] [data-slot="close"]')) return
    const dialog = target.closest('[role="dialog"]')
    if (!dialog || seen.has(dialog)) return
    seen.add(dialog)
    if (event.relatedTarget instanceof Node && dialog.contains(event.relatedTarget)) return
    dialog.querySelector<HTMLElement>(`[data-slot="body"] :is(${FIELD})`)?.focus()
  })

  // 从「···」菜单里点一项打开弹窗：菜单的收起动画比弹窗打开慢，收完后 reka 会把光标还给菜单按钮。按钮在弹窗外，
  // 弹窗又把光标拦回来，落到标题栏的关闭钮上：刚放进搜索框的光标就丢了，接着按回车等于点关闭（合并顾客曾因此时好时坏）。
  // 所以光标已经在别的弹窗里时，收起的菜单、浮层不再把它往回拿。关的是弹窗自己，或光标还在收起的那层里，都照旧还光标。
  document.addEventListener('focusScope.autoFocusOnUnmount', (event) => {
    const closing = event.target
    const active = document.activeElement
    if (!(closing instanceof Element) || !active || closing.contains(active)) return
    const dialog = active.closest('[role="dialog"]')
    if (!dialog || dialog === closing || dialog.contains(closing)) return
    const trigger = document.getElementById(closing.getAttribute('aria-labelledby') ?? '')
    if (trigger && dialog.contains(trigger)) return
    event.preventDefault()
  }, true)
})
