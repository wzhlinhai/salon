import { storeTime } from './storeClock'

// 撞单：手上的单做到 until，后面那条预约（或私约占位）startsAt 就开始了，会晚 until − startsAt。
// 收银进行中那一行和首页时间线上写同一句「会晚 15 分（15:00 黄梓涵）」；后端已经算好撞了哪几条。
export interface Clash {
  startsAt: string
  until: string
  // 预约的顾客名（看不到时写「顾客」）；私约占位写「私约」。
  who: string
}

export function lateText(clashes: Clash[]) {
  // 后端只给真重叠的（预约开始早于 until），晚不出来的这里也不写，免得把算错的数写成「会晚 1 分」。
  const late = clashes.filter(c => Date.parse(c.until) > Date.parse(c.startsAt))
  if (!late.length) return ''
  // 写最早开始的那条，其余只报个数。
  const first = late.reduce((a, b) => (Date.parse(b.startsAt) < Date.parse(a.startsAt) ? b : a))
  const minutes = Math.ceil((Date.parse(first.until) - Date.parse(first.startsAt)) / 60_000)
  const more = late.length > 1 ? `，另有 ${late.length - 1} 条` : ''
  return `将延迟 ${minutes} 分钟（${storeTime(first.startsAt)} ${first.who}${more}）`
}
