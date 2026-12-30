// 顾客安全提醒的叫法：开单、收银、今天、预约和顾客详情共用。
export const safetyLabelNames: Record<string, string> = {
  allergy: '过敏',
  scalp_sensitive: '头皮敏感',
  recent_chemical: '近期烫染'
}

// 一条安全提醒写成一句：「过敏：染膏过敏，须做皮试」。
export function safetyLabelText(label: { kind: string, note: string | null }) {
  return [safetyLabelNames[label.kind] ?? '安全提醒', label.note?.trim()].filter(Boolean).join('：')
}

// 没记过敏的顾客要烫染时提醒的那句，顾客详情、收银单、今天页和预约详情同一句。
export const ASK_ALLERGY = '未记录过敏信息，烫染前须确认'

// 这些项目里有没有染或烫（项目是哪一类见 useItemKinds）。
export function isChemical(kinds: Record<string, string>, itemIds: string[]) {
  return itemIds.some(id => kinds[id] === 'dye' || kinds[id] === 'perm')
}
