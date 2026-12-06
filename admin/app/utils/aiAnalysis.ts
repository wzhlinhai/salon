import type { components } from '~/utils/api'

// AI 用 analyze_data 写代码分析数据的一次记录（get_ai_conversation 里挂在那条回答上）。
export type AiAnalysis = components['schemas']['ConversationAnalysis']
export type AiAnalysisImage = components['schemas']['ConversationImage']

// 后端的数据集名（backend/internal/analysisdata）翻成店里的说法；没见过的名字原样显示。
const DATASET_LABELS: Record<string, string> = {
  orders: '订单',
  order_items: '订单明细',
  items: '项目',
  payments: '收款',
  performance: '员工业绩',
  staff: '员工',
  customers: '顾客',
  cards: '卡',
  card_ledger: '卡余额变动'
}

export function datasetLabel(name: string): string {
  return DATASET_LABELS[name] ?? name
}

// 折叠那一行的话：「AI 写代码分析了订单、收款数据」，没跑成的补一句为什么。
export function analysisSummary(a: Pick<AiAnalysis, 'datasets' | 'exit_code' | 'timed_out'>): string {
  const names = a.datasets.map(datasetLabel).join('、')
  const head = names ? `AI 写代码分析了${names}数据` : 'AI 写代码分析了数据'
  if (a.timed_out) return `${head}（超时没跑完）`
  if (a.exit_code !== 0) return `${head}（代码出错）`
  return head
}
