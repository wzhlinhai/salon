import type { components } from '~/utils/api'
import { storeTime } from '~/utils/storeClock'

// 在岗状态（get_staff_floor）翻成一句话：首页「在岗」、轮牌页、开单派人下拉共用，三处说法一样（设计审查 P0-4、P0-5）。
// 「轮到」只认后端给的 next_staff_id，前端不自己推下一位；有挂单的人照样可能轮到，写「轮到·在忙」，由前台决定。
// 这个文件不用 Nuxt 的自动导入，单元测试（test/unit）能直接引。
type StaffFloor = components['schemas']['StaffFloor']

export interface StaffStatus {
  text: string
  // 轮到、服务中用墨色加粗（DESIGN.md：服务中、下一位不用标签）；其余是知道就行的灰字。
  strong: boolean
}

export interface StaffStatusOptions {
  // 只看这一个轮牌（轮牌页）；不填看所有在用的轮牌。
  queueID?: string
  // 顾客名：没有 customer.view 或没认出来时返回空串，状态里就不写做谁。
  customerName?: (customerID: string) => string
}

export function staffStatus(floor: StaffFloor | null | undefined, staffID: string, options: StaffStatusOptions = {}): StaffStatus | null {
  if (!floor) return null
  const person = floor.staff.find(s => s.staff.id === staffID)
  const queues = options.queueID ? floor.queues.filter(q => q.id === options.queueID) : floor.queues
  const turns = queues.flatMap(q => q.entries.filter(e => e.staff_id === staffID))
  const next = queues.some(q => q.next_staff_id === staffID)
  const serving = person?.serving ?? []
  if (next && serving.length) return { text: '轮到·在忙', strong: true }
  if (next) return { text: '轮到', strong: true }
  if (serving.length) {
    const names = [...new Set(serving.map(s => options.customerName?.(s.customer_id) ?? '').filter(Boolean))]
    const end = serving.reduce((latest, s) => (Date.parse(s.ends_at) > Date.parse(latest) ? s.ends_at : latest), serving[0]?.ends_at ?? '')
    return { text: ['服务中', names.length ? `做${names.join('、')}` : '', `至 ${storeTime(end)}`].filter(Boolean).join('·'), strong: true }
  }
  if (turns.some(t => t.status === 'serving')) return { text: '服务中', strong: true }
  const resting = turns.find(t => t.status === 'resting')
  if (resting) return { text: resting.rest_until ? `休息到 ${storeTime(resting.rest_until)}` : '休息', strong: false }
  if (turns.some(t => t.status === 'covered')) return { text: '盖牌', strong: false }
  if (person?.next_appointment_at) return { text: `${storeTime(person.next_appointment_at)} 有约`, strong: false }
  if (turns.some(t => t.status === 'waiting')) return { text: '在等', strong: false }
  if (turns.length) return { text: '未到岗', strong: false }
  return null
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
