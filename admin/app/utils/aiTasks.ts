import type { components } from './api'
import { formatStamp } from './datetime'

export type StaffTask = components['schemas']['StaffTask']

const DAYS = ['一', '二', '三', '四', '五', '六', '日']

// 什么时候办：「每天 09:00」「每周一、五 09:00」「每月 5 日 09:00」；一次性的由下次时间说明，不写。
export function taskRepeatText(task: Pick<StaffTask, 'repeat' | 'at_time' | 'weekdays' | 'month_day'>) {
  if (task.repeat === 'daily') return `每天 ${task.at_time}`
  if (task.repeat === 'weekly') return `每周${task.weekdays.map(d => DAYS[d - 1]).join('、')} ${task.at_time}`
  if (task.repeat === 'monthly') return `每月 ${task.month_day} 日 ${task.at_time}`
  return ''
}

// 名字下面那行：重复方式，加下次时间或状态。
export function taskMeta(task: StaffTask, now = new Date()) {
  const next = task.status === 'paused'
    ? '已暂停'
    : task.status === 'done' ? `已于 ${formatStamp(task.last_run_at ?? task.due_at, now)} 执行` : `下次 ${formatStamp(task.due_at, now)}`
  return [taskRepeatText(task), next].filter(Boolean).join('，')
}
