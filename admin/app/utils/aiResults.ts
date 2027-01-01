import type { components, paths } from './api'
import { storeDateTime } from './storeClock'

// 设置里的「AI 成效」：把 get_ai_health_metrics 的数换成店主看得懂的话，不含请求。
export type AiResults = components['schemas']['AIHealthMetrics']
type Alert = components['schemas']['AIHealthAlert']
type Operation = keyof paths extends infer P ? P extends `/api/ops/${infer Name}` ? Name : never : never

// AI 能起草或直接做的每件事的短名。操作改名或删掉时类型检查会报错；后端新加、这里没写的显示「其他操作」。
const OPERATIONS = {
  compose_draft: '连着办几件事',
  open_order: '开单', add_order_item: '加项目', remove_order_item: '去掉项目', reprice_order_item: '改价', set_order_item_staff: '换做的人', set_paid_item_staff: '结账后换人', merge_orders: '合并挂单', checkout_orders: '结账', void_order: '撤单', cancel_collection: '撤销收款', refund_collection: '退款', create_aftersale: '售后单',
  create_appointment: '预约', reschedule_appointment: '改约', cancel_appointment: '取消预约', confirm_appointment: '确认预约', complete_appointment: '完成预约', mark_no_show: '记爽约', create_block: '私约占位', cancel_block: '取消占位',
  create_customer: '顾客建档', update_customer_profile: '改顾客资料', add_customer_phone: '补手机号', change_customer_phone: '改手机号', add_safety_label: '记安全提醒', revoke_safety_label: '撤销安全提醒', assign_customer_responsible: '分配负责人', hand_over_customers: '移交顾客', merge_customers: '合并顾客', create_customer_source: '新建顾客来源', update_customer_source: '改顾客来源', record_service: '服务记录',
  open_card: '开卡', recharge_card: '充值', refund_card: '退卡', upgrade_card: '升级卡', adjust_card: '更正卡', transfer_card_balance: '转卡余额', create_card_type: '新建卡类型', update_card_type: '改卡类型', create_card_upgrade_rule: '新建升级规则', update_card_upgrade_rule: '改升级规则', issue_red_packet: '发红包', revoke_red_packet: '撤回红包', repay_debt: '还欠款', register_historical_debt: '登记历史欠款',
  open_groupbuy_order: '团购开单', link_coupon_order: '团购券关联单', unlink_coupon_order: '取消券关联', create_groupbuy_deal: '新建团购商品', update_groupbuy_deal: '改团购商品', record_groupbuy_settlement: '录团购结算',
  join_rotation: '到岗排牌', leave_rotation: '离岗', assign_turn: '派活', release_turn: '撤销接客', skip_staff: '跳过', cover_turn: '盖牌', uncover_turn: '取消盖牌', rest_staff: '临时休息', end_rest: '结束休息', drag_turn: '调牌序', set_half_turn_items: '半轮项目', create_rotation_queue: '新建轮牌队列', update_rotation_queue: '改轮牌队列', set_queue_members: '改队列成员',
  create_shift: '新建班次', deactivate_shift: '停用班次', set_staff_shift: '排班次', add_punch: '补卡', void_punch: '作废补卡', approve_attendance: '核准考勤', revoke_attendance_approval: '撤销考勤核准',
  create_staff: '新建员工', update_staff: '改员工资料', deactivate_staff: '员工离职', reactivate_staff: '恢复员工', set_staff_roles: '改员工角色', create_level: '新建级别', update_level: '改级别', create_position: '新建岗位', update_position: '改岗位',
  set_base_salary: '改底薪', add_payroll_adjustment: '工资加减项', delete_payroll_adjustment: '删工资加减项', lock_payroll_month: '锁定工资', save_commission_scheme: '改提成方案',
  close_day: '日结', seal_day: '封账', unseal_day: '撤销封账',
  create_item: '新建项目', update_item: '改项目', create_item_category: '新建项目类别', update_item_category: '改项目类别', change_setting: '改设置', change_settings: '改多项设置', rename_store: '改店名',
  add_trend_keywords: '加热点关键词', delete_trend_keyword: '删热点关键词', add_trend_accounts: '加公众号', delete_trend_account: '删公众号'
} as const satisfies Partial<Record<Operation, string>>

export const operationName = (key: string) => (OPERATIONS as Record<string, string>)[key] ?? '其他操作'

// 没有分母时是「还没有」，不是 0%。
export const percentText = (part: number, whole: number) => whole > 0 ? `${Math.round(part / whole * 100)}%` : ''
// 回复用时：10 秒以内留一位小数。
export const secondsText = (ms: number) => ms > 0 ? `${ms < 9950 ? (ms / 1000).toFixed(1) : Math.round(ms / 1000)} 秒` : ''

// 顶上四个数：每个写明分子分母，没有分母的说还没有。
export function resultFigures({ execution: e, slotfill: s, proactive: p }: AiResults) {
  const adopted = e.drafts_confirmed + e.drafts_confirmed_modified
  const handled = adopted + e.drafts_rejected + e.drafts_expired
  const oneShot = s.direct + s.draft
  return [
    { key: 'adopted', label: '草稿采纳率', text: percentText(adopted, handled), note: handled ? `${handled} 份里确认了 ${adopted} 份` : '还没有处理过的草稿' },
    { key: 'one-shot', label: '一句话办成', text: percentText(oneShot, s.total), note: s.total ? `${s.total} 次里 ${oneShot} 次没再追问` : '还没有让 AI 填过单' },
    { key: 'undone', label: '直接做完又撤回', text: percentText(e.direct_undone, e.direct_actions), note: e.direct_actions ? `直接做了 ${e.direct_actions} 次，撤回 ${e.direct_undone} 次` : '还没有直接做过' },
    { key: 'read', label: '提醒已读', text: percentText(p.reminders_acted, p.reminders_sent), note: p.reminders_sent ? `发了 ${p.reminders_sent} 条，读了 ${p.reminders_acted} 条` : '还没有发过提醒' }
  ]
}

export function draftRows({ execution: e }: AiResults) {
  const pending = e.drafts_total - e.drafts_confirmed - e.drafts_confirmed_modified - e.drafts_rejected - e.drafts_expired
  return [
    { label: '原样确认', value: e.drafts_confirmed },
    { label: '改后确认', value: e.drafts_confirmed_modified },
    { label: '被拒绝', value: e.drafts_rejected },
    { label: '过期没处理', value: e.drafts_expired },
    { label: '等待确认', value: pending }
  ]
}

export function fillRows({ slotfill: s }: AiResults) {
  return [
    { label: '一句话办成', value: s.direct + s.draft },
    { label: '列出几项让人选', value: s.choice },
    { label: '缺信息，再问', value: s.missing },
    { label: '和现有安排冲突', value: s.conflict },
    { label: '出错', value: s.error }
  ]
}

// 整段时间一次都没用过：页面只写一句话，不摆一排空格子。
export function unused({ execution: e, slotfill: s, proactive: p }: AiResults) {
  return !e.chat_turns && !e.drafts_total && !e.direct_actions && !s.total && !p.reminders_sent
}

// 后端的告警说明带内部叫法，这里换成店主的话；没写到的照后端原文。
const ALERTS: Record<string, string> = {
  failed_events: '近 24 小时 AI 后台任务失败偏多',
  retrying_events: '有 AI 后台任务连续失败，只剩最后一次重试',
  slotfill_hit_rate: '近 24 小时一句话办成的不到一半',
  direct_action_undo: '近 24 小时 AI 直接做的事撤回偏多',
  online_faithfulness_drop: '近 7 天抽查，回答和店里数据对不上的偏多',
  online_relevancy_drop: '近 7 天抽查，答非所问的偏多',
  online_loop_spike: '近 7 天抽查，AI 反复查同一件事的偏多'
}

export function alertText({ kind, detail }: Pick<Alert, 'kind' | 'detail'>) {
  if (kind.startsWith('tool_errors:')) return '近 24 小时 AI 用到的一项功能经常出错'
  return ALERTS[kind] ?? detail.replace(/（第 \d+ 次触发）$/, '')
}

export const alertSince = (alert: Pick<Alert, 'triggered_at'>) => `${storeDateTime(alert.triggered_at)} 起`
