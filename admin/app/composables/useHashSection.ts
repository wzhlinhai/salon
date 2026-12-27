// 带 #锚点 进来时滚到那一区。各区的数陆续到、页面一直在长，所以开头几秒里长一次就重新对一次；人自己动了就停。
export function useHashSection(root: Ref<HTMLElement | null>) {
  const route = useRoute()
  let observer: ResizeObserver | undefined
  let timer: ReturnType<typeof setTimeout> | undefined

  function stop() {
    observer?.disconnect()
    clearTimeout(timer)
    for (const name of ['wheel', 'pointerdown', 'keydown']) window.removeEventListener(name, stop)
  }

  function go() {
    stop()
    const id = route.hash.slice(1)
    if (!id || !root.value) return
    observer = new ResizeObserver(() => document.getElementById(id)?.scrollIntoView())
    observer.observe(root.value)
    timer = setTimeout(stop, 4000)
    for (const name of ['wheel', 'pointerdown', 'keydown']) window.addEventListener(name, stop, { passive: true })
  }

  onMounted(go)
  watch(() => route.hash, go)
  onBeforeUnmount(stop)
}
