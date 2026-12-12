// 预约网格一列里时间重叠的块并排画（设计审查 P1-7）：连着重叠的一串算一组，组里按开始时间依次放进第一条空出来的道，
// 整组按道数平分列宽；不和别的重叠的块仍占整列。start、end 是同一把尺子上的数（分钟）。
export interface Span {
  key: string
  start: number
  end: number
}

export interface Lane {
  // 第几道，从 0 数
  lane: number
  // 这一组共几道
  lanes: number
}

export function laneLayout(spans: Span[]) {
  const out = new Map<string, Lane>()
  const sorted = [...spans].sort((a, b) => a.start - b.start || b.end - a.end)
  let group: { key: string, lane: number }[] = []
  // 每一道最后一块的结束；组里最晚的结束。
  let laneEnds: number[] = []
  let groupEnd = -Infinity
  const close = () => {
    for (const item of group) out.set(item.key, { lane: item.lane, lanes: laneEnds.length })
    group = []
    laneEnds = []
  }
  for (const span of sorted) {
    if (span.start >= groupEnd) close()
    let lane = laneEnds.findIndex(end => end <= span.start)
    if (lane < 0) lane = laneEnds.push(span.end) - 1
    else laneEnds[lane] = span.end
    group.push({ key: span.key, lane })
    groupEnd = group.length === 1 ? span.end : Math.max(groupEnd, span.end)
  }
  close()
  return out
}
