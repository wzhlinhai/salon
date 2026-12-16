// 单次异步操作（保存、撤销、提交等）共用的请求有效期与加载态管理（CODING_STANDARDS「管理后台」）：
// run/post 统一在 finally 里按有效期复位状态，避免断网或异常后卡在加载中；卸载或 invalidate 时作废在途请求。
export type GuardedActionOptions = 'next' | 'hold' | {
  mode?: 'next' | 'hold'
  key?: string
  onError?: (error: unknown) => void
}

function parseOptions(opts?: GuardedActionOptions) {
  return typeof opts === 'string' ? { mode: opts } : (opts ?? {})
}

export function useGuardedAction() {
  const guard = useRequestGuard()
  const toast = useToast()
  const key = ref('')
  const busy = computed(() => key.value !== '')

  async function run<T>(
    fn: (current: () => boolean) => Promise<T>,
    opts?: GuardedActionOptions
  ): Promise<T | undefined> {
    const { mode = 'next', key: actionKey = '1' } = parseOptions(opts)
    const current = mode === 'hold' ? guard.hold() : guard.next()
    key.value = actionKey
    try {
      return await fn(current)
    } finally {
      if (current()) key.value = ''
    }
  }

  async function post<R extends { data?: unknown, error?: unknown }, T = NonNullable<R['data']>>(
    call: () => Promise<R>,
    onSuccess?: (data: T, current: () => boolean) => void | Promise<void>,
    opts?: GuardedActionOptions
  ): Promise<T | null> {
    const { onError } = parseOptions(opts)
    return (await run(async (current) => {
      const { data, error } = await call()
      if (!current()) return null
      if (!data) {
        if (onError) onError(error)
        toast.add({ title: errorText(error), color: 'error' })
        return null
      }
      await onSuccess?.(data as T, current)
      return data as T
    }, opts)) ?? null
  }

  function invalidate() {
    guard.invalidate()
    key.value = ''
  }

  return { busy, key, run, post, next: guard.next, hold: guard.hold, invalidate }
}
