// 交办选项的中文叫法（工单 #421）。选项是门店 AI 建交办时给的短代码（小写字母和下划线），
// 常见的在这里翻成中文；不认识的照原样显示，下划线换成空格。
const LABELS: Record<string, string> = {
  approved: '同意',
  rejected: '不同意',
  yes: '是',
  no: '否',
  done: '已完成',
  confirmed: '确认',
  declined: '拒绝',
  later: '稍后处理'
}

export function requestOptionLabel(option: string) {
  return LABELS[option] ?? option.replaceAll('_', ' ')
}
