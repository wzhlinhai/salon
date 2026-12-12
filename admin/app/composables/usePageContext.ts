import { cleanPageContext, type PageContext } from '~/utils/pageContext'

// 当前页面告诉 AI 它在看什么（页面名、正在看的顾客/单/预约、选中的日期）。
// 整个前台只有一个当前页面，所以用模块级的一个格子：页面挂载时登记，卸载时（还是自己登记的才）清掉，
// 这样新页面先登记、旧页面后卸载也不会把新页面的清掉。
// 员工发消息时 useAiChat 取一次当前值随消息带上；后端按员工权限重新查，看不到的不带给 AI。
let current: { read: () => PageContext | undefined } | null = null

export function usePageContext(read: () => PageContext | undefined) {
  const entry = { read }
  current = entry
  if (getCurrentInstance()) {
    onBeforeUnmount(() => {
      if (current === entry) current = null
    })
  }
}

// 取当前页面的上下文；没有登记或没有格式对的内容时返回 undefined。
export function currentPageContext(): PageContext | undefined {
  return cleanPageContext(current?.read())
}
