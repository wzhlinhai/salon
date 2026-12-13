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
    // 等这次 focusin 派发完再挪：reka 的焦点圈也在听 focusin，记下「最后在弹窗里的焦点」。在这里同步挪，它会在挪完之后
    // 才处理关闭钮这次，记成关闭钮；之后焦点一被拿出弹窗（比如打开它的菜单收起时把焦点还给菜单按钮），就被拦回关闭钮上，
    // 填写项里的光标丢了，再按回车等于点关闭（合并顾客曾因此时好时坏）。这里的第一次落到关闭钮总是 reka 打开时用脚本聚焦的，
    // 微任务要等整次派发结束才跑；用户自己 Tab 过来时上面已经返回了。
    const field = dialog.querySelector<HTMLElement>(`[data-slot="body"] :is(${FIELD})`)
    if (field) {
      queueMicrotask(() => {
        if (document.activeElement === target) field.focus()
      })
    }
  })
})
