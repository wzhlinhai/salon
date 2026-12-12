import type { components } from '~/utils/api'

// AI 对话里的点选卡片（工单 #615）：AI 开单、约人、改约时把员工原话填进槽位，后端解析不唯一（重名顾客、项目、员工、
// 顾客有几个预约）就出卡片，员工点一下候选，把编号填回槽位再提交（submit_fill），不用再跟 AI 多说一轮。
// 开单卡片（op 为 fill_order）的槽位在 slots，预约卡片（fill_appointment）的在 booking。
export type FillCard = components['schemas']['FillCard']
export type FillField = components['schemas']['FillField']
export type OrderSlots = components['schemas']['OrderSlots']
export type AppointmentSlots = components['schemas']['AppointmentSlots']

// 卡片现在的样子：待点选、点完还缺东西要在对话里说、已经起好草稿。
export type FillCardState = 'choose' | 'ask' | 'drafted'

export function fillCardState(card: FillCard): FillCardState {
  if (card.draft_id) return 'drafted'
  if (card.fields.length) return 'choose'
  return 'ask'
}

// 每个要点选的槽位问一句：后端给了问话（点完项目后补选谁做）就用它；否则顾客问「是哪位」，性别问「男客还是女客」，项目和员工问「是哪个」。
export function fieldQuestion(field: FillField): string {
  if (field.question) return field.question
  if (field.path === 'gender') return '是男客还是女客？'
  if (field.path === 'customer' || field.path === 'staff') return `「${field.text}」是哪位？`
  if (/\.who$/.test(field.path)) return `「${field.text}」是哪位？`
  return `「${field.text}」是哪个？`
}

// 把选中的编号填进槽位：gender 填值，其余路径（customer、items[0].item、items[0].staff[1].who）填进那个引用的 id。
// 返回新的一份，不改传进来的；路径对不上返回 null。
export function applyChoice(slots: OrderSlots, path: string, id: string): OrderSlots | null {
  // 卡片在响应式状态里，structuredClone 复制不了代理，槽位只有 JSON 值，按 JSON 复制。
  const next = JSON.parse(JSON.stringify(slots)) as OrderSlots
  if (path === 'gender') {
    if (id !== 'male' && id !== 'female') return null
    next.gender = id
    return next
  }
  if (path === 'customer') {
    if (!next.customer) return null
    next.customer.id = id
    return next
  }
  const item = /^items\[(\d+)\]\.item$/.exec(path)
  if (item) {
    const it = next.items?.[Number(item[1])]
    if (!it) return null
    it.item.id = id
    return next
  }
  const staff = /^items\[(\d+)\]\.staff\[(\d+)\]\.who$/.exec(path)
  if (staff) {
    const who = next.items?.[Number(staff[1])]?.staff?.[Number(staff[2])]
    if (!who) return null
    who.who.id = id
    return next
  }
  return null
}

// 预约卡片的 applyChoice：路径是 customer、staff、appointment（要改的那个预约）、items[0]，填进那个引用的 id。
// 返回新的一份，不改传进来的；路径对不上返回 null。
export function applyBookingChoice(booking: AppointmentSlots, path: string, id: string): AppointmentSlots | null {
  const next = JSON.parse(JSON.stringify(booking)) as AppointmentSlots
  if (path === 'customer' || path === 'staff' || path === 'appointment') {
    const ref = next[path]
    if (!ref) return null
    ref.id = id
    return next
  }
  const item = /^items\[(\d+)\]$/.exec(path)
  if (item) {
    const it = next.items?.[Number(item[1])]
    if (!it) return null
    it.id = id
    return next
  }
  return null
}
