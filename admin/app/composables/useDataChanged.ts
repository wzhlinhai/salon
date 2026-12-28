import { dataChangedBus, type DataDomain } from '~/utils/dataChanged'

// 整个页面共用一条总线（见 utils/dataChanged.ts）；只在浏览器里用。
const bus = dataChangedBus()

// 通知：这些数据域刚被改了。
export function notifyDataChanged(domains: readonly string[] | undefined) {
  if (!domains) return
  forgetWarm()
  bus.notify(domains)
}

// 页面订阅：这些数据域被 AI 或草稿确认改了就调 reload；组件卸载时自动退订。
export function onDataChanged(domains: readonly DataDomain[], reload: () => void) {
  const off = bus.subscribe(domains, reload)
  if (getCurrentInstance()) onBeforeUnmount(off)
  return off
}
