// 弹窗表单的一次打开拥有独立请求有效期；关闭、重开或卸载后，旧请求不能写回。
export function useModalForm() {
  const guard = useRequestGuard()
  const toast = useToast()
  const open = ref(false)
  const loading = ref(false)
  const saving = ref(false)

  function invalidate() {
    guard.invalidate()
    loading.value = false
    saving.value = false
  }

  watch(open, (value) => {
    if (!value) invalidate()
  }, { flush: 'sync' })

  function begin(reset?: () => void) {
    invalidate()
    reset?.()
    open.value = true
  }

  async function load(run: (current: () => boolean) => Promise<void>) {
    const current = guard.hold()
    loading.value = true
    try {
      await run(current)
    } finally {
      if (current()) loading.value = false
    }
  }

  async function save(run: (current: () => boolean) => Promise<void>) {
    if (!open.value || loading.value || saving.value) return
    const current = guard.hold()
    saving.value = true
    try {
      await run(current)
    } finally {
      if (current()) saving.value = false
    }
  }

  async function loadPost<R extends { data?: unknown, error?: unknown }, T = NonNullable<R['data']>>(
    call: () => Promise<R>,
    onSuccess?: (data: T, current: () => boolean) => void | Promise<void>
  ): Promise<T | null> {
    let result: T | null = null
    await load(async (current) => {
      const { data, error } = await call()
      if (!current()) return
      if (!data) {
        toast.add({ title: errorText(error), color: 'error' })
        return
      }
      result = data as T
      await onSuccess?.(data as T, current)
    })
    return result
  }

  async function post<R extends { data?: unknown, error?: unknown }, T = NonNullable<R['data']>>(
    call: () => Promise<R>,
    onSuccess?: (data: T, current: () => boolean) => void | Promise<void>,
    opts?: { onSaved?: (data: T) => void | Promise<void> }
  ): Promise<T | null> {
    let result: T | null = null
    await save(async (current) => {
      const { data, error } = await call()
      if (!data) {
        if (current()) toast.add({ title: errorText(error), color: 'error' })
        return
      }
      result = data as T
      await opts?.onSaved?.(data as T)
      if (!current()) return
      await onSuccess?.(data as T, current)
    })
    return result
  }

  return { open, loading, saving, begin, load, loadPost, save, post }
}
