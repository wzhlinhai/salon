import createClient, { type Middleware } from 'openapi-fetch'
import type { paths } from '~/utils/api'

const TOKEN_KEY = 'salon_token'

export function getToken(): string | null {
  return localStorage.getItem(TOKEN_KEY)
}

export function setToken(token: string | null) {
  if (token) localStorage.setItem(TOKEN_KEY, token)
  else localStorage.removeItem(TOKEN_KEY)
}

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

let client: ReturnType<typeof createClient<paths>> | null = null

export function useApi() {
  if (!client) {
    client = createClient<paths>({ baseUrl: useRuntimeConfig().public.apiBase as string })
    client.use(auth)
    // 回来的正文损坏时 openapi-fetch 会抛错；一样转成普通错误，页面写「加载失败」给重试，不会一直转圈。
    const post = client.POST
    client.POST = ((...args: Parameters<typeof post>) => post(...args).catch((error: unknown) => ({ error, response: Response.error() }))) as typeof post
  }
  return client
}

// 后端错误的说明文字（RFC 9457 problem details 的 detail 字段）。
export function errorText(error: unknown): string {
  if (error && typeof error === 'object') {
    const e = error as { detail?: string, errors?: { message?: string }[] }
    if (e.errors?.length) return e.errors.map(x => x.message).join('；')
    if (e.detail) return e.detail
  }
  return '操作失败'
}
