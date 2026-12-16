// 响应媒体查询（窄屏切换、工作台侧栏自动收起）：挂上时同步当前状态，卸载时解绑。
export function useMediaQuery(query: string) {
  const matches = ref(false)
  let list: MediaQueryList | undefined

  function sync(event?: MediaQueryListEvent) {
    matches.value = event ? event.matches : (list?.matches ?? false)
  }

  onMounted(() => {
    list = window.matchMedia(query)
    sync()
    list.addEventListener('change', sync)
  })
  onBeforeUnmount(() => list?.removeEventListener('change', sync))

  return matches
}
