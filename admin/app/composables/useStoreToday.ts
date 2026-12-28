import { storeTodayState } from '~/utils/storeToday'

// 门店当前状态（营业日 + 这一天执行的门店设置），见 utils/storeToday.ts。
// 用法：const store = useStoreToday()；const today = await store.load()，读不到时 today 为 null、store.error 写原因。
export function useStoreToday() {
  const state = storeTodayState(async () => {
    const { data, error } = await useApi().POST('/api/ops/get_settings', { body: {} })
    return data ? { data } : { error: errorText(error) }
  })
  // 刚看过别的页面时先用上次读到的营业日，页面不用等；load 照样重新问，跨了日界线、改了设置读到就换。
  const kept = useKept('store-today', { data: state.data })

  async function load() {
    const today = await state.load()
    if (state.data.value && today) kept.save()
    else if (state.error.value) kept.drop()
    return today
  }

  return { ...state, load }
}
