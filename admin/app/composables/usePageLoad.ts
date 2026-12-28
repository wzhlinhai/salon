import { pageLoadState, type PageLoadOptions, type Requests } from '~/utils/pageLoad'
import type { Ref } from 'vue'
import type { DataDomain } from '~/utils/dataChanged'

// 页面读取，见 utils/pageLoad.ts：错误说明用 errorText，提示用 toast，组件卸载时作废还在路上的读取。
// keep：再打开这一页时先摆上次读到的 refs，读到了原地换，没读到就撤掉（见 utils/kept.ts）。
// refreshOn：这些数据域被 AI 或草稿确认改了就重新读一次（#616，见 composables/useDataChanged.ts）。
export function usePageLoad<const T extends Requests>(options: PageLoadOptions<T> & { refreshOn?: readonly DataDomain[], keep?: { name: string, refs: Record<string, Ref> } }) {
  const toast = useToast()
  const kept = options.keep ? useKept(options.keep.name, options.keep.refs) : null
  const state = pageLoadState({
    ...options,
    apply: (results) => {
      options.apply(results)
      kept?.save()
    },
    hasData: () => {
      kept?.drop()
      return options.hasData()
    }
  } as PageLoadOptions<T>, {
    describe: errorText,
    notify: title => toast.add({ title, color: 'error' })
  })
  if (getCurrentInstance()) onBeforeUnmount(state.invalidate)
  if (options.refreshOn?.length) onDataChanged(options.refreshOn, () => void state.load())
  return state
}
