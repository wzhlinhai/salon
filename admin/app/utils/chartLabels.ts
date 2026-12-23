// 图表线尾的名字：各自尽量对着线尾，挤在一起时按上下顺序错开至少 gap，并留在 min 到 max 之间。
export function spreadLabels(ys: number[], gap: number, min: number, max: number): number[] {
  const order = ys.map((_, i) => i).sort((a, b) => ys[a]! - ys[b]! || a - b)
  const out = [...ys]
  let floor = min
  for (const i of order) {
    out[i] = Math.max(ys[i]!, floor)
    floor = out[i]! + gap
  }
  let ceil = max
  for (const i of order.reverse()) {
    out[i] = Math.min(out[i]!, ceil)
    ceil = out[i]! - gap
  }
  return out
}
