import type { components } from './api'

// 今天谁接了谁：从轮牌流水里认出每次接客、是轮到的还是点的、接的哪张单。不碰接口、不碰 Vue，单元测试直接引。
type RotationEvent = components['schemas']['RotationEvent']
type Turn = components['schemas']['Turn']
type Order = components['schemas']['Order']

export interface Round { id: string, at: string, staff: RotationEvent['staff'], designated: boolean, orderId: string | null, parallel: boolean }

// 接客之后开的、他在单上、还没被别人认走的挂单里，最早开的那张。
function servingOrder(orders: Order[], staffId: string, since: string, claimed: Set<string | null>) {
  const from = Date.parse(since)
  return orders
    .filter(o => o.status === 'open' && !claimed.has(o.id) && Date.parse(o.opened_at) >= from && o.items.some(i => !i.removed_at && i.positions.some(p => p.staff_id === staffId)))
    .sort((a, b) => Date.parse(a.opened_at) - Date.parse(b.opened_at))[0] ?? null
}

// events 按发生先后，返回新的在前。撤销接客抵掉这人上一次接客。
// 接的是哪位顾客：这人接客之后第一次结账记下的单；还在做的，找他名下最早开的挂单。
export function rotationRounds(events: RotationEvent[], turns: Turn[], orders: Order[]): Round[] {
  const kept: Round[] = []
  const stacks: Record<string, Round[]> = {}
  const drop = (round: Round | undefined) => round && kept.splice(kept.indexOf(round), 1)
  for (const e of events) {
    const stack = (stacks[e.staff.id] ??= [])
    if (e.kind === 'assign' || e.kind === 'assign_parallel') {
      const parallel = e.kind === 'assign_parallel'
      // 撤销只影响这段服务；首单换人后不能连上一段已结清的接客一起撤掉。
      if (!parallel) stack.length = 0
      const round = { id: e.id, at: e.created_at, staff: e.staff, designated: parallel || !!e.designated, orderId: e.order_id, parallel }
      stack.push(round)
      kept.push(round)
    } else if (e.kind === 'release') {
      // 撤销整段服务：穿插的点客连同这段服务的第一次接客一起抵掉。
      for (let round = stack.pop(); round; round = stack.pop()) {
        drop(round)
        if (!round.parallel) break
      }
    } else if (e.kind === 'release_on_checkout') {
      // 单上换了人：这次接客不算他的（#476）。
      let at = stack.findLastIndex(r => r.orderId === e.order_id)
      if (at < 0) at = stack.findLastIndex(r => !r.orderId && !r.parallel)
      if (at >= 0) drop(stack.splice(at, 1)[0])
    } else if (e.order_id && e.kind.startsWith('advance') && !stack.some(r => r.orderId === e.order_id)) {
      const open = stack.findLast(r => !r.orderId)
      if (open) open.orderId = e.order_id
    }
  }
  // 已经认过的单不再配给别人。
  const claimed = new Set(kept.map(r => r.orderId).filter(Boolean))
  for (const turn of turns) {
    if (turn.status !== 'serving') continue
    const last = stacks[turn.staff.id]?.at(-1)
    if (!last || last.orderId) continue
    last.orderId = turn.serving_order_id ?? servingOrder(orders, turn.staff.id, last.at, claimed)?.id ?? null
    if (last.orderId) claimed.add(last.orderId)
  }
  return kept.reverse()
}

// 今天接了几位：轮到的和点的分开数。
export function roundTally(rounds: Round[], staffId: string) {
  const own = rounds.filter(r => r.staff.id === staffId)
  if (!own.length) return '今日未接客'
  const designated = own.filter(r => r.designated).length
  const round = own.length - designated
  return [`今日接客 ${own.length} 位`, round && `轮牌 ${round}`, designated && `点客 ${designated}`].filter(Boolean).join('，')
}

const EVENT_TEXT: Partial<Record<RotationEvent['kind'], string>> = {
  join: '到岗', leave: '离岗', assign_parallel: '服务中加接点客',
  release: '撤销接客，不计轮次', release_on_checkout: '更换服务人员，不计本次接客',
  cover: '盖牌', uncover: '取消盖牌', rest_end: '休息结束，回到等待',
  advance_whole: '结账，计一轮，排到队尾', advance_half: '结账，计半轮',
  advance_designated_no_turn: '点客结账，不占轮', advance_parallel: '本单已结账，仍有服务中顾客，位置不变'
}

export function rotationEventText(e: RotationEvent): string {
  const reason = e.reason ? `（${e.reason}${e.note ? `：${e.note}` : ''}）` : ''
  if (e.kind === 'assign') return e.designated ? '点客接客' : '轮牌接客'
  if (e.kind === 'skip') return `被跳过${reason}`
  if (e.kind === 'auto_skip') return `自动跳过${reason}`
  if (e.kind === 'rest') return `临时休息 ${e.minutes ?? ''} 分钟`
  if (e.kind === 'drag') return `${(e.to_position ?? 0) < (e.from_position ?? 0) ? '顺序提前' : '顺序延后'}${reason}`
  return EVENT_TEXT[e.kind] ?? e.kind
}
