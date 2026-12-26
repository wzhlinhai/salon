// 柱状图的横刻度：一到三条，落在 1、2、5 乘十的整数次方上，最高的柱子不超过图高。
export function chartTicks(peak: number) {
  if (peak <= 0) return []
  const unit = 10 ** Math.floor(Math.log10(peak))
  const step = [0.2, 0.5, 1, 2, 5].map(n => n * unit).find(n => peak / n < 3.5) ?? unit
  const ticks: number[] = []
  for (let n = 1; n * step <= peak; n++) ticks.push(n * step)
  return ticks
}

// 刻度上的字：上万写「4 万」，不到的照写。
export function tickLabel(value: number) {
  return value >= 10_000 ? `${Number((value / 10_000).toFixed(1))} 万` : value.toLocaleString('zh-CN')
}
