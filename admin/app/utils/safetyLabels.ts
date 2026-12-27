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
