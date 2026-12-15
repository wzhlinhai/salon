// 放在 UFormField 里时，Nuxt UI 用字段自己的报错状态（没报错就是 false）盖掉子输入框传下去的 aria-invalid，
// 读屏就读不出「无效」。把真实状态同步到原生 input，并监听属性被改写时恢复。
export function useAriaInvalidSync(
  field: Readonly<Ref<{ inputRef?: HTMLInputElement | null } | null>>,
  invalid: Ref<boolean>
) {
  function syncInvalid() {
    const el = field.value?.inputRef
    if (!el) return
    const now = el.getAttribute('aria-invalid')
    if (invalid.value) {
      if (now !== 'true') el.setAttribute('aria-invalid', 'true')
    } else if (now === 'true' && !el.getAttribute('aria-describedby')?.includes('-error')) {
      el.removeAttribute('aria-invalid')
    }
  }

  watch([invalid, () => field.value?.inputRef], syncInvalid, { flush: 'post' })
  let observer: MutationObserver | undefined
  watch(() => field.value?.inputRef, (el) => {
    observer?.disconnect()
    if (!el) return
    observer = new MutationObserver(syncInvalid)
    observer.observe(el, { attributes: true, attributeFilter: ['aria-invalid', 'aria-describedby'] })
  }, { flush: 'post' })
  onBeforeUnmount(() => observer?.disconnect())
}
