// 选项目时前排放几个（DESIGN.md「从长名单里挑几个」），其余靠搜。
export const COMMON_ITEMS = 6

// 做得多的排前面，取前几个；没有次数时照列表原来的顺序。常用之外、已经选中的也留在后面，搜完点上后看得见。
export function commonItems<T extends { id: string }>(items: T[], times: Map<string, number>, picked: string[]): T[] {
  const common = [...items]
    .sort((a, b) => (times.get(b.id) ?? 0) - (times.get(a.id) ?? 0))
    .slice(0, COMMON_ITEMS)
  const ids = new Set(common.map(item => item.id))
  return [...common, ...items.filter(item => !ids.has(item.id) && picked.includes(item.id))]
}
