// 表单字段校验错误与聚焦第一个出错字段的共用助手（card-types、rotation 等弹窗表单）。
export function useFieldErrors() {
  const errors = reactive<Record<string, string>>({})

  function clear(key?: string) {
    if (key !== undefined) {
      if (errors[key]) Reflect.deleteProperty(errors, key)
      return
    }
    for (const k of Object.keys(errors)) Reflect.deleteProperty(errors, k)
  }

  function focus(container: HTMLElement | null | undefined, field: string) {
    void nextTick(() => {
      const host = container?.querySelector<HTMLElement>(`[data-field="${field}"]`)
      const target = host?.matches('input, select, textarea, button')
        ? host
        : (host?.querySelector<HTMLElement>('input, select, textarea') ?? host?.querySelector<HTMLElement>('button'))
      target?.focus()
    })
  }

  function fail(key: string, message: string, container?: HTMLElement | null) {
    clear()
    errors[key] = message
    if (container) focus(container, key)
    return false
  }

  return { errors, clear, focus, fail }
}
