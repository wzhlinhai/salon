// 旧网址先转到并进去的那一页；未登录跳到登录页；页面声明了所需权限而当前员工没有时，跳到无权限页。
export default defineNuxtRouteMiddleware(async (to) => {
  if (to.path === '/login') return
  const moved = redirectFor(to.path, to.query)
  if (moved) return navigateTo(moved, { replace: true })
  if (!getToken()) return navigateTo('/login')
  const { me, load, can } = useMe()
  // 登录过期时 useApi 已经清掉凭证；凭证还在就是没读到，外壳写原因给重试。
  if (!me.value && !(await load())) return getToken() ? undefined : navigateTo('/login')
  const permission = to.meta.permission
  if (permission && !can(permission)) return navigateTo('/forbidden')
})
