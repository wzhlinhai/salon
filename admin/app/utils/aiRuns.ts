import type { components } from '~/utils/api'

// AI 运行记录页用的小工具：事件、对象、状态在页面上的叫法，一次运行的标题。
// 运行记录只给人看 AI 做了什么，后端的 kind 认不出时原样显示，不拦。

// 收件箱事件的种类（后端 storeai.Event*）。
export const RUN_EVENT_LABELS: Record<string, string> = {
  follow_up_due: '跟进到点',
  periodic_due: '定时检查',
  request: '交办',
  request_answered: '交办有了回答',
  late_answer: '晚到的回答',
  coupon_redeemed: '团购券核销',
  coupon_linked: '团购券关联单据',
  coupon_unlinked: '团购券取消关联',
  coupon_revoked: '团购核销撤销',
  aftersale_created: '新售后单',
  aftersale_resolved: '售后单审批完',
  chat_message: '员工发话',
  draft_resolved: '草稿处理完'
}

// 一次运行围绕的业务对象（后端 storeai.Subject* 等）。
export const RUN_SUBJECT_LABELS: Record<string, string> = {
  coupon_redemption: '团购核销',
  aftersale: '售后单',
  payroll_month: '工资月',
  digest: '汇总',
  ai_failure: 'AI 出错',
  ai_alert_check: 'AI 告警检查',
  ai_alert: 'AI 告警'
}

export type RunStatus = 'active' | 'waiting' | 'closed'

// 运行状态：办完的灰标签，在等的黄标签（要有人回话），进行中的不用标签色（DESIGN.md 标签色一节）。
export const RUN_STATUS_LABELS: Record<RunStatus, string> = {
  active: '进行中',
  waiting: '在等',
  closed: '办完'
}

export function runEventLabel(kind: string): string {
  return RUN_EVENT_LABELS[kind] ?? kind
}

// 一次运行的标题：围绕的对象，加上接进来的事件；都没有时叫「AI 自己的一次运行」。
export function runTitle(run: { subject: { kind: string } | null, events: { kinds: string[] } }): string {
  const parts: string[] = []
  if (run.subject) parts.push(RUN_SUBJECT_LABELS[run.subject.kind] ?? run.subject.kind)
  const kinds = run.events.kinds.map(runEventLabel)
  if (kinds.length) parts.push(kinds.join('、'))
  return parts.join(' · ') || 'AI 自己的一次运行'
}

// 计划进度：没有清单不显示，有清单写「计划 2/5」。
export function runPlanText(plan: { total: number, done: number }): string {
  return plan.total ? `计划 ${plan.done}/${plan.total}` : ''
}

// 一次运行怎么结束的（后端 storeai.End*，工单 #495）：软收尾是 AI 自己在时限、打转或花费到顶前收了尾。
export const END_REASONS = ['natural', 'wrap_up_time', 'wrap_up_loop', 'wrap_up_budget', 'deadline', 'failed'] as const

export const END_REASON_LABELS: Record<string, string> = {
  natural: '自然结束',
  wrap_up_time: '时间快到收尾',
  wrap_up_loop: '查询打转收尾',
  wrap_up_budget: '花费到顶收尾',
  deadline: '撞上时限',
  failed: '失败'
}

export function endReasonLabel(reason: string): string {
  return END_REASON_LABELS[reason] ?? reason
}

// 一次运行的用量（后端 aiusage.UsageFigures，工单 #552）：没调过模型不显示；调过但没估出花费写「花费未估算」，不写 0。
type RunUsage = Pick<components['schemas']['UsageFigures'], 'calls' | 'input_tokens' | 'cached_input_tokens' | 'output_tokens' | 'estimated_cost'>

export function runCostText(usage: RunUsage): string {
  if (!usage.calls) return ''
  return usage.estimated_cost == null ? '花费未估算' : `¥${usage.estimated_cost}`
}

const tokenFormat = new Intl.NumberFormat('zh-CN')

// 详情里的一行：调了几次模型、输入（含缓存命中）和输出 token、花费。
export function runUsageText(usage: RunUsage): string {
  if (!usage.calls) return ''
  const input = `输入 ${tokenFormat.format(usage.input_tokens)} token`
  const cached = usage.cached_input_tokens ? `（缓存命中 ${tokenFormat.format(usage.cached_input_tokens)}）` : ''
  return `调了 ${usage.calls} 次模型 · ${input}${cached} · 输出 ${tokenFormat.format(usage.output_tokens)} token · ${runCostText(usage)}`
}

// 工具名后面跟参数原文；参数是 JSON 时排开显示（运行记录和对话调用过程共用）。
export function prettyArguments(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return text
  }
}

// 一轮对话的耗时：不到 10 秒写一位小数（「3.2 秒」），再长写整数秒。
export function turnDurationText(ms: number): string {
  const seconds = ms / 1000
  return seconds < 10 ? `${seconds.toFixed(1)} 秒` : `${Math.round(seconds)} 秒`
}
