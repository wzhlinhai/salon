import type { components } from '~/utils/api'

type Draft = components['schemas']['Draft']
type MyReminder = components['schemas']['MyReminder']

// 待处理（工单 #424）：人要处理的事的统一入口，把待确认的草稿和 AI 提醒排成四组。
// 一条提醒带出的草稿（草稿的 reminder_id 指向它）和提醒合成一条，草稿不再在别处单独出现；
// 指向的提醒不在列表里（被折进汇总、还没发出）的草稿当独立草稿。

export type InboxEntry
  = | { kind: 'reminder', reminder: MyReminder, drafts: Draft[] }
    | { kind: 'draft', draft: Draft }

export interface InboxGroups {
  // 要你确认：本人能确认的草稿；带这种草稿的提醒合成一条放在这里。
  confirm: InboxEntry[]
  // 提醒：没看过的、或带着本人还没处理的交办的，「要马上处理」→ 当日 → 每周，同档新的在前。
  reminders: InboxEntry[]
  // 已看过：点过「知道了」、没有待处理交办、AI 还没撤回的提醒。
  seen: InboxEntry[]
  // 我起草的：本人起草、本人不能确认（等店长确认）的草稿。这是在等别人，不计数。
  mine: Draft[]
  // 底栏和首页的数：能确认的草稿一张算一件，「提醒」组一件事算一件。
  count: number
}

// 一条话题的父条或任一条后续没读，这条话题就算没读。
export function reminderUnread(item: MyReminder) {
  return !item.read_at || item.replies.some(reply => !reply.read_at)
}

// 乐观标已读的占位值：仅作客户端已读/未读状态判定，不取浏览器本地时钟，成功后再以后端时间戳覆盖。
export const OPTIMISTIC_READ_MARK = 'optimistic'

export interface OptimisticReadSnapshot {
  read_at: string | null
  children: Array<string | null>
}

// 乐观标为已读（保留原本已有的后端 read_at），返回失败时用于回滚的快照。
export function applyOptimisticReminderRead(item: MyReminder): OptimisticReadSnapshot {
  const children = [...item.replies, ...item.notifications]
  const snapshot: OptimisticReadSnapshot = {
    read_at: item.read_at,
    children: children.map(child => child.read_at)
  }
  item.read_at ??= OPTIMISTIC_READ_MARK
  for (const child of children) child.read_at ??= OPTIMISTIC_READ_MARK
  return snapshot
}

// 保存失败时按快照恢复提醒及其后续、汇总子项的原始 read_at。
export function restoreOptimisticReminderRead(item: MyReminder, snapshot: OptimisticReadSnapshot) {
  item.read_at = snapshot.read_at
  const children = [...item.replies, ...item.notifications]
  children.forEach((child, i) => {
    child.read_at = snapshot.children[i] ?? null
  })
}

// 交办没处理完，看过了也还是要办的事（工单 #421）。
export function reminderPending(item: MyReminder) {
  return reminderUnread(item) || !!item.request
}

// 一件事有后续时，以最新那句的时间排。
export function reminderLatest(item: MyReminder) {
  return item.replies.at(-1)?.sent_at ?? item.sent_at
}

// to 是页面网址；conversation 不为空时打开的是 AI 面板里的那个对话，不换页。
export interface SubjectLink {
  to?: string
  conversation?: string
  label: string
}

// 员工自己的定时任务办完（或没办成）的提醒：只告诉本人结果，不是要马上处理的事。
export function taskReminder(item: Pick<MyReminder, 'subject_kind'>) {
  return item.subject_kind === 'ai_conversation'
}

function linkForSubjectKind(kind: string, id: string, can: (permission: string) => boolean): SubjectLink | null {
  switch (kind) {
    case 'ai_conversation':
      return { conversation: id, label: '打开对话' }
    case 'coupon_redemption':
      return can('order.create') && can('groupbuy.redeem') ? { to: '/cashier', label: '关联订单' } : null
    case 'aftersale':
      return can('aftersales.manage') ? { to: '/cashier#aftersales', label: '处理售后' } : null
    case 'payroll_month':
      return can('payroll.manage') ? { to: '/staff', label: '查看工资表' } : null
    case 'appointment':
      return can('booking.manage') ? { to: '/bookings', label: '查看预约' } : null
    case 'order':
      return can('order.create') ? { to: '/cashier', label: '打开收银台' } : null
    case 'closing_day':
      return can('closing.daily') ? { to: '/cashier?view=close', label: '查看日结' } : null
    default:
      return null
  }
}

// 提醒对应的业务页面入口：按主题种类和本人权限返回深链；汇总条目里带有可处理主题时也给出入口。
export function reminderSubjectLink(item: MyReminder, can: (permission: string) => boolean): SubjectLink | null {
  const direct = linkForSubjectKind(item.subject_kind, item.subject_id, can)
  if (direct) return direct
  for (const n of item.notifications) {
    const nested = linkForSubjectKind(n.subject_kind, n.subject_id, can)
    if (nested) return nested
  }
  return null
}

// 点「问 AI 处理」时带入对话框的预填内容。
export function reminderAiPrompt(item: MyReminder): string {
  const latest = item.replies.at(-1) ?? item
  return `处理该提醒：${latest.body}`
}

const TIER_ORDER: Record<MyReminder['tier'], number> = { now: 0, daily: 1, weekly: 2 }

function newestFirst(a: string, b: string) {
  return a < b ? 1 : a > b ? -1 : 0
}

function entryTime(entry: InboxEntry) {
  if (entry.kind === 'draft') return entry.draft.created_at
  const times = [reminderLatest(entry.reminder), ...entry.drafts.map(draft => draft.created_at)]
  return times.reduce((max, t) => (t > max ? t : max))
}

export function groupInbox(drafts: Draft[], reminders: MyReminder[], staffId: string | undefined): InboxGroups {
  const pending = drafts.filter(draft => draft.status === 'pending')
  const listed = new Set(reminders.map(item => item.id))
  const attached = new Map<string, Draft[]>()
  for (const draft of pending) {
    if (draft.reminder_id && listed.has(draft.reminder_id)) {
      attached.set(draft.reminder_id, [...(attached.get(draft.reminder_id) ?? []), draft])
    }
  }

  const confirm: InboxEntry[] = []
  const reminderRows: InboxEntry[] = []
  const seen: InboxEntry[] = []
  let count = 0
  for (const reminder of reminders) {
    const own = attached.get(reminder.id) ?? []
    const entry: InboxEntry = { kind: 'reminder', reminder, drafts: own }
    const confirmable = own.filter(draft => draft.can_confirm).length
    if (confirmable) {
      confirm.push(entry)
      count += confirmable
    } else if (reminderPending(reminder)) {
      reminderRows.push(entry)
      count++
    } else {
      seen.push(entry)
    }
  }
  const loose = pending.filter(draft => !draft.reminder_id || !listed.has(draft.reminder_id))
  for (const draft of loose) {
    if (draft.can_confirm) {
      confirm.push({ kind: 'draft', draft })
      count++
    }
  }

  confirm.sort((a, b) => newestFirst(entryTime(a), entryTime(b)))
  reminderRows.sort((a, b) => {
    if (a.kind !== 'reminder' || b.kind !== 'reminder') return 0
    return TIER_ORDER[a.reminder.tier] - TIER_ORDER[b.reminder.tier] || newestFirst(entryTime(a), entryTime(b))
  })
  seen.sort((a, b) => newestFirst(entryTime(a), entryTime(b)))
  const mine = loose
    .filter(draft => !draft.can_confirm && draft.initiator === staffId)
    .sort((a, b) => newestFirst(a.created_at, b.created_at))
  return { confirm, reminders: reminderRows, seen, mine, count }
}
