import type { components } from './api'
import { countText } from './money'

type Schema = components['schemas']

// 做过多少次：主做和协助分开写，协助的人不等于会做这个项目。
export function staffItemTimes(item: Pick<Schema['StaffItemHistory'], 'lead_count' | 'assist_count'>) {
  return [
    item.lead_count ? `主做 ${countText(item.lead_count)} 次` : '',
    item.assist_count ? `协助 ${countText(item.assist_count)} 次` : ''
  ].filter(Boolean).join('，')
}

// 用时下面一行：先和全店比，再和自己之前比；一样就写差不多，没有可比的就不写。
export function staffItemPace(timing: Pick<Schema['StaffItemTiming'], 'minutes' | 'previous_minutes' | 'store_minutes'>) {
  if (timing.minutes === null) return ''
  const parts = timing.store_minutes === null ? [] : [`全店 ${timing.store_minutes} 分钟`]
  if (timing.previous_minutes !== null) {
    const saved = timing.previous_minutes - timing.minutes
    parts.push(saved === 0 ? '和之前差不多' : `比之前${saved > 0 ? '快' : '慢'} ${Math.abs(saved)} 分钟`)
  }
  return parts.join('，')
}
