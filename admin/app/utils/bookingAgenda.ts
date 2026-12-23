// 预约页在手机上的清单（DESIGN.md「手机」）：一天的预约和到店占用按时间排；只看一位员工时中间插上空着的时段，点了就能约。
export interface AgendaSpan { key: string, start: number, end: number }
export type AgendaRow<T> = { kind: 'entry', key: string, start: number, end: number, item: T } | { kind: 'gap', key: string, start: number, end: number }

// 不到半小时的空做不了一单，不列。
const MIN_GAP = 30

export function agendaRows<T extends AgendaSpan>(items: T[], free: { from: number, to: number } | null): AgendaRow<T>[] {
  const sorted = [...items].sort((a, b) => a.start - b.start || a.end - b.end || a.key.localeCompare(b.key))
  const rows: AgendaRow<T>[] = []
  let cursor = free?.from ?? 0
  const gap = (until: number) => {
    if (free && until - cursor >= MIN_GAP) rows.push({ kind: 'gap', key: `gap-${cursor}`, start: cursor, end: until })
  }
  for (const item of sorted) {
    gap(free ? Math.min(item.start, free.to) : 0)
    rows.push({ kind: 'entry', key: item.key, start: item.start, end: item.end, item })
    cursor = Math.max(cursor, item.end)
  }
  gap(free?.to ?? 0)
  return rows
}
