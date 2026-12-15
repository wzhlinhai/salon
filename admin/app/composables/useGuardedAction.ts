// 单次异步操作（保存、撤销、提交等）共用的请求有效期与加载态管理（CODING_STANDARDS「管理后台」）：
// run/post 统一在 finally 里按有效期复位状态，避免断网或异常后卡在加载中；卸载或 invalidate 时作废在途请求。
export function useGuardedAction() {
  const guard = useRequestGuard()
  const toast = useToast()
  const busy = ref(false)

  async function run<T>(
    fn: (current: () => boolean) => Promise<T>,
    mode: 'next' | 'hold' = 'next'
  ): Promise<T | undefined> {
    const current = mode === 'hold' ? guard.hold() : guard.next()
    busy.value = true
    try {
      return await fn(current)
    } finally {
      if (current()) busy.value = false
    }
  }

  async function post<T>(
    call: () => Promise<{ data?: T, error?: unknown }>,
    onSuccess?: (data: T, current: () => boolean) => void | Promise<void>,
    mode: 'next' | 'hold' = 'next'
  ): Promise<T | null> {
    return (await run(async (current) => {
      const { data, error } = await call()
      if (!current()) return null
      if (!data) {
        toast.add({ title: errorText(error), color: 'error' })
        return null
      }
      await onSuccess?.(data, current)
      return data
    }, mode)) ?? null
  }

  function invalidate() {
    guard.invalidate()
    busy.value = false
  }

  return { busy, run, post, next: guard.next, hold: guard.hold, invalidate }
}
