import createClient, { type Middleware } from 'openapi-fetch'
import type { paths } from '~/utils/api'
import { isRead, warmStore } from '~/utils/warm'

const TOKEN_KEY = 'salon_token'

export function getToken(): string | null {
  return localStorage.getItem(TOKEN_KEY)
}

export function setToken(token: string | null) {
  if (token) localStorage.setItem(TOKEN_KEY, token)
  else localStorage.removeItem(TOKEN_KEY)
  // 换了人：上一位看过的、提前读的都不留。
  forgetKept()
  warmed.clear()
}

const warmed = warmStore<Promise<{ error?: unknown }>>()
let send: ReturnType<typeof createClient<paths>>['POST'] | undefined

// 提前读一个接口，几秒内同样的读取接着用这一份（见 utils/warm.ts、composables/useWarm.ts）。
export const warm = ((path: string, options: { body: unknown }) => {
  useApi()
  warmed.put(path, options.body, () => (send as unknown as (path: string, options: unknown) => Promise<{ error?: unknown }>)(path, options))
}) as unknown as (...args: Parameters<ReturnType<typeof createClient<paths>>['POST']>) => void
export const forgetWarm = warmed.clear

// 所有请求都经过后端的业务操作接口层，权限以后端检查为准；页面只是按权限隐藏入口。
const auth: Middleware = {
  onRequest({ request }) {
    const token = getToken()
    if (token) request.headers.set('Authorization', `Bearer ${token}`)
    return request
  },
  // 将断网异常转成普通错误响应，让过期写操作也能走现有的失败提示分支。
  onError() {
    return new Response(JSON.stringify({ detail: '网络连接失败，请重试' }), {
      status: 503,
      headers: { 'Content-Type': 'application/problem+json' }
    })
  },
  async onResponse({ request, response }) {
    const token = getToken()
    const authorization = token ? `Bearer ${token}` : null
    if (response.status === 401 && !response.url.endsWith('/api/auth/login') && request.headers.get('Authorization') === authorization) {
      setToken(null)
      useState('me').value = null
      await navigateTo('/login')
    }
    return response
  }
}

// 网关自己回的 502、504 不是 problem details，正文里没有状态码（甚至没有正文）：补上，页面才知道是服务器出错。
export function withStatus<R extends { error?: unknown, response: Response }>(result: R): R {
  if (result.response.ok) return result
  const error = result.error
  if (error && typeof error === 'object' && 'status' in error) return result
  return { ...result, error: { ...(error && typeof error === 'object' ? error : {}), status: result.response.status } }
}

let client: ReturnType<typeof createClient<paths>> | null = null

export function useApi() {
  if (!client) {
    client = createClient<paths>({ baseUrl: useRuntimeConfig().public.apiBase as string })
    client.use(auth)
    // 回来的正文损坏时 openapi-fetch 会抛错；一样转成普通错误，页面写「加载失败」给重试，不会一直转圈。
    const post = client.POST
    const plain = ((...args: Parameters<typeof post>) => post(...args).then(withStatus).catch((error: unknown) => ({ error, response: Response.error() }))) as typeof post
    send = plain
    client.POST = ((...args: Parameters<typeof post>) => {
      const path = String(args[0])
      if (!isRead(path)) {
        // 写之前读的、写的途中读的都可能是改之前的数。
        warmed.clear()
        return plain(...args).finally(warmed.clear)
      }
      // 提前读的那次没成就重新读，不把那次的错误摆出来。
      const early = warmed.take(path, (args[1] as { body?: unknown } | undefined)?.body)
      return early ? early.then(result => result.error ? plain(...args) : result) : plain(...args)
    }) as typeof post
  }
  return client
}

const STATUS_TEXT: Record<number, string> = {
  401: '登录已失效，请重新登录',
  403: '没有操作权限',
  404: '记录不存在或已删除，请刷新',
  409: '当前状态不能操作，请刷新后重试',
  422: '填写内容有误，请检查',
  429: '操作过于频繁，请稍后重试'
}
const chinese = (text: string | undefined): text is string => !!text && /\p{Script=Han}/u.test(text)

// 后端错误的说明文字（RFC 9457 problem details 的 detail 字段）。
// 业务规则的说明是中文，照写；框架自带的是英文（not found、internal error），店员看不懂，按状态码换成中文和下一步。
export function errorText(error: unknown): string {
  if (error && typeof error === 'object') {
    const e = error as { status?: number, detail?: string, errors?: { message?: string }[] }
    const messages = e.errors?.map(x => x.message).filter(chinese)
    if (messages?.length) return messages.join('；')
    if (chinese(e.detail)) return e.detail
    if (e.status && e.status >= 500) return '服务器出错，请稍后重试'
    if (e.status && STATUS_TEXT[e.status]) return STATUS_TEXT[e.status]!
  }
  return '操作失败'
}
