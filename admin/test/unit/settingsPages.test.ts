import { describe, expect, it } from 'vitest'
import { aiSettingSubgroups, changedCount, currentSection, isRatio, matchSettings, ratioName, settingIntegerError, settingSections } from '~/utils/settingsPages'

const groups = [{ key: 'business', label: '营业' }, { key: 'ai', label: 'AI 提醒' }]

describe('settingSections', () => {
  it('门店在最前，后端分组照原顺序，顾客来源和修改记录在后', () => {
    expect(settingSections(groups, true, false).map(s => s.key)).toEqual(['store', 'business', 'ai', 'sources', 'changes'])
  })

  it('不能看修改记录的人没有这一组', () => {
    expect(settingSections(groups, false, false).map(s => s.key)).toEqual(['store', 'business', 'ai', 'sources'])
  })

  it('有连接商家后台权限的人多一组商家后台，在顾客来源和修改记录之间', () => {
    expect(settingSections(groups, true, true).map(s => s.key)).toEqual(['store', 'business', 'ai', 'sources', 'platforms', 'changes'])
  })

  it('能看趋势报表的人多一组行业趋势，在顾客来源之后', () => {
    expect(settingSections(groups, true, true, true).map(s => s.key)).toEqual(['store', 'business', 'ai', 'sources', 'trends', 'platforms', 'changes'])
  })
})

describe('currentSection', () => {
  it('地址里的组存在就用它，不存在或没写回第一组', () => {
    const sections = settingSections(groups, false, false)
    expect(currentSection(sections, 'ai')?.key).toBe('ai')
    expect(currentSection(sections, 'nope')?.key).toBe('store')
    expect(currentSection(sections, undefined)?.key).toBe('store')
  })
})

const row = (key: string, label: string, hint: string, isDefault: boolean) => ({ key, label, hint, group: 'performance', is_default: isDefault })

describe('changedCount', () => {
  it('只数不是系统默认的', () => {
    expect(changedCount([row('a', '甲', '', true), row('b', '乙', '', false), row('c', '丙', '', false)])).toBe(2)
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
      ['AI 直接执行', ['ai_direct_rest_staff']],
      ['预算与运行限制', ['ai_daily_cost_limit_yuan']],
      ['其他', ['ai_future_unknown_flag']]
    ])
  })
})
