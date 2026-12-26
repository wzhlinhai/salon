import type { components } from '~/utils/api'

// 每个工具共用同一种点选视图，服务端根据路径和候选编号写回槽位。
export type FillCard = components['schemas']['FillCard']
export type FillField = components['schemas']['FillField']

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
  if (field.path === 'gender') return '请选择男客或女客'
  if (field.path === 'customer' || field.path === 'staff') return `请选择「${field.text}」对应的人员`
  if (/\.who$/.test(field.path)) return `请选择「${field.text}」对应的人员`
  return `请选择「${field.text}」对应的选项`
}
