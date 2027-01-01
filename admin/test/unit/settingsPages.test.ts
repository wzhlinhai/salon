import { describe, expect, it } from 'vitest'
import { aiSettingSubgroups, blockItems, isRatio, matchSettings, placeOf, ratioName, ruleValueText, sectionLabel, settingIntegerError, switchValues, visibleSections } from '~/utils/settingsPages'

const row = (key: string, label: string, hint: string, isDefault: boolean) => ({ key, label, hint, group: 'performance', is_default: isDefault })

describe('目录', () => {
  const keysFor = (...own: string[]) => visibleSections(p => (Array.isArray(p) ? p : [p]).some(x => own.includes(x))).flatMap(g => g.items.map(s => s.key))

  it('没有任何管理权限的人只看到规则页', () => {
    expect(keysFor()).toEqual(['store', 'booking', 'rotation', 'cashier', 'card-types', 'commission', 'ai', 'ai-memory', 'ai-skills'])
  })

  it('有哪项权限就多哪一页，团购两种权限有一种就行', () => {
    expect(keysFor('platform.browse')).toContain('groupbuy-deals')
    expect(keysFor('settings.manage')).toEqual(expect.arrayContaining(['items', 'groupbuy-deals']))
    expect(keysFor('staff.manage')).toContain('options')
    expect(keysFor('report.view')).toContain('ai-results')
    expect(keysFor('audit_log.view').at(-1)).toBe('changes')
  })

  it('一组里一页都没有时，组名也不出现', () => {
    expect(visibleSections(() => false).map(g => g.label)).toEqual(['营业', '价目', '员工', 'AI'])
  })
})

describe('规则归到哪一页', () => {
  const place = (key: string, group: string) => {
    const p = placeOf({ key, group })
    return `${sectionLabel(p.section)}/${p.label}`
  }

  it('规则跟着它管的东西走', () => {
    expect(place('card_refund_fee_percent', 'cashier')).toBe('卡与储值/退卡')
    expect(place('void_window_minutes', 'cashier')).toBe('收银与售后/撤单')
    expect(place('draft_dual_confirm', 'business')).toBe('AI 助理/AI')
    expect(place('attendance_grace_minutes', 'business')).toBe('班次/迟到和早退')
    expect(place('performance_ratio_cash', 'performance')).toBe('业绩与提成/各支付方式业绩比例')
  })

  it('没认出来的新规则落到门店的「其他」，不会消失', () => {
    expect(place('future_rule', 'future')).toBe('门店/其他')
    expect(blockItems([{ ...row('future_rule', '新规则', '', true), group: 'future' }], 'store', 'other')).toHaveLength(1)
  })
})

describe('行上的值', () => {
  it('带单位，按分存的写成元，0 写不限', () => {
    expect(ruleValueText({ key: 'void_window_minutes', kind: 'integer' }, 30)).toBe('30 分钟')
    expect(ruleValueText({ key: 'ai_budget_store_run_cents', kind: 'integer' }, 0)).toBe('不限')
    expect(ruleValueText({ key: 'payroll_auto_lock_day', kind: 'integer' }, 5)).toBe('每月 5 日')
  })

  it('只有开关两项的才当开关', () => {
    expect(switchValues({ kind: 'choice', options: [{ value: 'on', label: '开' }, { value: 'off', label: '关' }] })).toEqual({ on: 'on', off: 'off' })
    expect(switchValues({ kind: 'choice', options: [{ value: 'full', label: '全额' }, { value: 'half', label: '减半' }] })).toBeNull()
    expect(switchValues({ kind: 'integer' })).toBeNull()
  })
})

describe('业绩比例', () => {
  it('按 key 前缀认出比例项，支付方式列去掉「业绩比例」', () => {
    expect(isRatio('performance_ratio_cash')).toBe(true)
    expect(isRatio('performance_split')).toBe(false)
    expect(ratioName('卡余额赠送金业绩比例')).toBe('卡余额赠送金')
  })
})

describe('整数设置', () => {
  const range = { min: 0, max: 100 }

  it.each(['', '  ', null, undefined, NaN, Infinity, -Infinity])('空值和非有限数 %s 不能作为 0 或恢复默认提交', (value) => {
    expect(settingIntegerError(range, value)).toBe('请填写数字')
  })

  it('按目录校验整数范围，包括允许和不允许填 0 的项', () => {
    expect(settingIntegerError(range, 0)).toBeUndefined()
    expect(settingIntegerError(range, 100)).toBeUndefined()
    for (const value of [-1, 0.5, 101]) expect(settingIntegerError(range, value)).toBe('请填写 0 到 100 的整数')
    expect(settingIntegerError({ min: 1, max: 28 }, 0)).toBe('请填写 1 到 28 的整数')
  })
})

describe('matchSettings', () => {
  const items = [row('a', '营业日结束时间', '过了这个点算第二天', true), row('b', '现金业绩比例', '这种支付方式付的钱按百分之几计入业绩', true)]

  it('名字或说明里有就命中，空白不算输入', () => {
    expect(matchSettings(items, '结束').map(s => s.key)).toEqual(['a'])
    expect(matchSettings(items, '支付方式').map(s => s.key)).toEqual(['b'])
    expect(matchSettings(items, '  ')).toEqual([])
  })
})

describe('aiSettingSubgroups', () => {
  it('按主题归入小节，未识别的键落到末尾「其他」不漏项', () => {
    const sample = [
      row('ai_daily_digest_at', '当日汇总', '', true),
      row('ai_coupon_link_wait_minutes', '团购券检查', '', true),
      row('ai_revisit_list_at', '回访时间', '', true),
      row('ai_direct_rest_staff', '直接休息', '', true),
      row('ai_daily_cost_limit_yuan', '每日上限', '', true),
      row('ai_future_unknown_flag', '未来新项', '', true)
    ]
    expect(aiSettingSubgroups(sample).map(g => [g.label, g.items.map(i => i.key)])).toEqual([
      ['通知与汇总', ['ai_daily_digest_at']],
      ['团购与交办', ['ai_coupon_link_wait_minutes']],
      ['回访与工资检查', ['ai_revisit_list_at']],
      ['AI 可直接执行，无需确认', ['ai_direct_rest_staff']],
      ['费用与运行限制', ['ai_daily_cost_limit_yuan']],
      ['其他', ['ai_future_unknown_flag']]
    ])
  })
})
