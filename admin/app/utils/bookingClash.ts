import { storeTime } from './storeClock'

// 撞单：手上的单做到 until，后面那条预约（或私约占位）startsAt 就开始了，会晚 until − startsAt。
// 收银进行中那一行和首页时间线上写同一句「会晚 15 分（15:00 黄梓涵）」；后端已经算好撞了哪几条。
export interface Clash {
  startsAt: string
  until: string
  // 预约的顾客名；私约占位写「私约」。
  who: string
}

export function lateText(clashes: Clash[]) {
  if (!clashes.length) return ''
  // 最早开始的那条晚得最多，写它；其余只报个数。
  const first = clashes.reduce((a, b) => (Date.parse(b.startsAt) < Date.parse(a.startsAt) ? b : a))
  const minutes = Math.max(1, Math.ceil((Date.parse(first.until) - Date.parse(first.startsAt)) / 60_000))
  const more = clashes.length > 1 ? `，还有 ${clashes.length - 1} 条` : ''
  return `会晚 ${minutes} 分（${storeTime(first.startsAt)} ${first.who}${more}）`
}
