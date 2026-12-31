// 一块内容原地换成另一块（待处理的一行变详情、只读变编辑）：高度从旧的走到新的，下面的内容跟着动，不跳。
// 在内容变之前调用（watch 默认时机就是），途中再变就从当前高度接着走。
const running = new WeakMap<HTMLElement, Animation>()

export async function easeHeight(el: HTMLElement | null | undefined) {
  if (!el || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
  const from = el.offsetHeight
  await nextTick()
  running.get(el)?.cancel()
  const to = el.offsetHeight
  if (!el.isConnected || from === to) return
  running.set(el, el.animate([{ height: `${from}px`, overflowY: 'clip' }, { height: `${to}px`, overflowY: 'clip' }], { duration: 200, easing: 'cubic-bezier(0.25, 0.5, 0.25, 1)' }))
}
