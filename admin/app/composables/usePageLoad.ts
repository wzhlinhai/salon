import { pageLoadState, type PageLoadOptions, type Requests } from '~/utils/pageLoad'
import type { DataDomain } from '~/utils/dataChanged'

// 页面读取，见 utils/pageLoad.ts：错误说明用 errorText，提示用 toast，组件卸载时作废还在路上的读取。
// refreshOn：这些数据域被 AI 或草稿确认改了就重新读一次（#616，见 composables/useDataChanged.ts）。
export function usePageLoad<const T extends Requests>(options: PageLoadOptions<T> & { refreshOn?: readonly DataDomain[] }) {
  const toast = useToast()
  const state = pageLoadState(options, {
    describe: errorText,
    notify: title => toast.add({ title, color: 'error' })
  })
  if (getCurrentInstance()) onBeforeUnmount(state.invalidate)
  if (options.refreshOn?.length) onDataChanged(options.refreshOn, () => void state.load())
  return state
}
