// 从名册点进档案、再从档案回来：点的那个名字从原来的位置移到新位置，换页不断开。
// 离开的一页记下名字在哪，到的一页拿来接着动；只接一次，隔着别的页面不接。
export interface NameHandoff { id: string, name: string, phone: string, rect: DOMRect, size: number }

let pending: NameHandoff | null = null

export function handOffName(id: string, name: string, phone: string, el: HTMLElement) {
  pending = { id, name, phone, rect: el.getBoundingClientRect(), size: parseFloat(getComputedStyle(el).fontSize) }
}

export function takeName(id?: string) {
  const taken = pending
  pending = null
  return taken && (!id || taken.id === id) ? taken : null
}

export function flyName(el: HTMLElement | null | undefined, from: NameHandoff) {
  if (!el || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
  const to = el.getBoundingClientRect()
  // 名字已经滚到看不见的地方就不动。
  if (to.bottom < 0 || to.top > window.innerHeight) return
  const scale = from.size / parseFloat(getComputedStyle(el).fontSize)
  const x = from.rect.left - to.left
  const y = from.rect.top + from.rect.height / 2 - to.top - to.height / 2
  el.animate([{ transform: `translate(${x}px, ${y}px) scale(${scale})`, transformOrigin: '0 50%' }, { transform: 'none', transformOrigin: '0 50%' }], { duration: 250, easing: 'cubic-bezier(0.05, 0.7, 0.1, 1)' })
}

// 从档案回名册：app.vue 换页默认滚回顶上，这一次由名册自己放回原来的位置。
export const useScrollKept = () => useState('scroll-kept', () => false)
export const pageScroller = () => document.getElementById('main')?.parentElement ?? null
