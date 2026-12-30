import type { components } from '~/utils/api'
import { storeTime } from '~/utils/storeClock'

// 在岗状态（get_staff_floor）翻成一句话：首页「在岗」、轮牌页、开单派人下拉共用，三处说法一样（设计审查 P0-4、P0-5）。
// 「轮到」只认后端给的 next_staff_id，前端不自己推下一位；有挂单的人照样可能轮到，写「轮到·在忙」，由前台决定。
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引。
type StaffFloor = components['schemas']['StaffFloor']

export interface StaffStatus {
  text: string
  // 轮到、服务中用深色加粗（DESIGN.md：服务中、下一位不用标签）；其余是知道就行的灰字。
  strong: boolean
}

export interface StaffStatusOptions {
  // 只看这一个轮牌（轮牌页）；不填看所有在用的轮牌。
  queueID?: string
  // 这个轮牌此刻轮到谁，取自同一次读回来的轮牌视图（get_rotation 和各写操作返回的 next_staff_id）。
  // 给了就用它，不用在岗状态里可能还没重读的那份，免得接散客、跳过之后标错人。
  next?: string | null
  // 顾客名：没有 customer.view 或没认出来时返回空串，状态里就不写做谁。
  customerName?: (customerID: string) => string
}

export function staffStatus(floor: StaffFloor | null | undefined, staffID: string, options: StaffStatusOptions = {}): StaffStatus | null {
  if (!floor) return null
  const person = floor.staff.find(s => s.staff.id === staffID)
  const queues = options.queueID ? floor.queues.filter(q => q.id === options.queueID) : floor.queues
  const turns = queues.flatMap(q => q.entries.filter(e => e.staff_id === staffID))
  const next = options.next !== undefined ? options.next === staffID : queues.some(q => q.next_staff_id === staffID)
  // 手上的挂单：任何岗位都算（助理、洗护也是在忙）。
  const busy = person?.open_orders ?? []
  if (next && busy.length) return { text: '轮到·在忙', strong: true }
  if (next) return { text: '轮到', strong: true }
  if (busy.length) {
    const names = [...new Set(busy.map(s => options.customerName?.(s.customer_id) ?? '').filter(Boolean))]
    const end = busy.reduce((latest, s) => (Date.parse(s.ends_at) > Date.parse(latest) ? s.ends_at : latest), busy[0]?.ends_at ?? '')
    return { text: ['服务中', names.length ? names.join('、') : '', `至 ${storeTime(end)}`].filter(Boolean).join('·'), strong: true }
  }
  // 牌上是服务中、但没有挂单（接了散客还没开单）。
  if (turns.some(t => t.status === 'serving')) return { text: '服务中', strong: true }
  const resting = turns.find(t => t.status === 'resting')
  if (resting) return { text: resting.rest_until ? `休息到 ${storeTime(resting.rest_until)}` : '休息', strong: false }
  if (turns.some(t => t.status === 'covered')) return { text: '盖牌', strong: false }
  if (person?.next_appointment_at) return { text: `${storeTime(person.next_appointment_at)} 有预约`, strong: false }
  if (turns.some(t => t.status === 'waiting')) return { text: '等待中', strong: false }
  if (turns.length) return { text: '未到岗', strong: false }
  return null
}

// 正在做的单写成一句「阿杰 预计 15:50 完成」：首页时间线、收银进行中列表共用（设计审查视觉统一：同一种状态全站一个说法）。
// 给了 now（页面每分钟走一次钟）再写还要多久；过了点改写「超时 12 分钟，阿杰」，超时在最前，行窄截断时也看得到。不走钟的页面不写，免得放着不动的数字过时。
export function servingText(who: string, endsAt: string, now?: number): string {
  const head = `${who ? `${who} ` : ''}预计 ${storeTime(endsAt)} 完成`
  if (now === undefined) return head
  const left = -Math.floor((now - Date.parse(endsAt)) / 60_000)
  if (left > 0) return `${head}，剩余 ${left} 分钟`
  return left < 0 ? [`超时 ${-left} 分钟`, who].filter(Boolean).join('，') : head
}

// 一张单上几个人各做到几点，写成几行：同一时间做完的并成一行（「林小雨、丁丁 预计 15:30 完成」），超时的在最前；没有时间的只列姓名、放最后。
export function servingRows(people: { name: string, endsAt?: string }[], now: number): string[] {
  const over = (at?: string) => !!at && now - Date.parse(at) >= 60_000
  const groups = new Map<string, { names: string[], endsAt?: string }>()
  for (const { name, endsAt } of people) {
    const key = endsAt ? servingText('', endsAt, over(endsAt) ? now : undefined) : ''
    const group = groups.get(key) ?? { names: [], endsAt }
    group.names.push(name)
    groups.set(key, group)
  }
  const rank = (at?: string) => at ? Date.parse(at) : Infinity
  return [...groups.values()]
    .toSorted((a, b) => rank(a.endsAt) - rank(b.endsAt))
    .map(({ names, endsAt }) => endsAt ? servingText(names.join('、'), endsAt, over(endsAt) ? now : undefined) : names.join('、'))
}

// 这张单上谁在做、各做到几点（取在岗状态里的挂单）：一人做几段取最晚的。
export function orderServing(floor: StaffFloor | null | undefined, orderID: string): Map<string, string> {
  const ends = new Map<string, string>()
  for (const person of floor?.staff ?? []) {
    for (const slot of person.open_orders) {
      if (slot.order_id !== orderID) continue
      const seen = ends.get(person.staff.id)
      if (!seen || Date.parse(slot.ends_at) > Date.parse(seen)) ends.set(person.staff.id, slot.ends_at)
    }
  }
  return ends
}

export interface StaffCandidate {
  id: string
  name: string
}

export interface StaffCandidates {
  // 能做这个岗位的人，按轮牌顺序（在多个牌上取第一个牌里的位置），不在牌上的排在后面。
  fit: StaffCandidate[]
  // 其他人（老板、前台、别的岗位）：放在最后，不藏起来。
  others: StaffCandidate[]
}

// 开单派人下拉：按岗位、按轮牌顺序排，不推举谁、不改轮次。
// options 是能选的全部员工（list_staff_options）；在岗状态还没读到时 fit 为空、全部放在 others 里，照原来的顺序。
export function staffCandidates(floor: StaffFloor | null | undefined, positionID: string, options: StaffCandidate[]): StaffCandidates {
  if (!floor) return { fit: [], others: [...options] }
  const rank = new Map<string, number>()
  floor.queues.forEach((queue) => {
    queue.entries.forEach((entry) => {
      if (!rank.has(entry.staff_id)) rank.set(entry.staff_id, rank.size)
    })
  })
  floor.staff.forEach((person) => {
    if (!rank.has(person.staff.id)) rank.set(person.staff.id, rank.size)
  })
  const positionOf = new Map(floor.staff.map(s => [s.staff.id, s.position_id]))
  const last = rank.size
  const order = (a: StaffCandidate, b: StaffCandidate) => (rank.get(a.id) ?? last) - (rank.get(b.id) ?? last)
  const fit = options.filter(o => positionOf.get(o.id) === positionID).sort(order)
  const others = options.filter(o => positionOf.get(o.id) !== positionID).sort(order)
  return { fit, others }
}
