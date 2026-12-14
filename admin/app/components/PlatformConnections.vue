<script setup lang="ts">
import type { components } from '~/utils/api'

// 连接商家后台（#559，ADR-0017）：店主在这里远程登录美团、点评商家后台，登录信息加密存在本店，AI 浏览时用它（只读）。
// 登录在弹窗里做：显示浏览器的实时截图（轮询），在截图上点、在输入框里打字转发过去；扫码或收短信都行。
type Connections = components['schemas']['PlatformConnections']
type Connection = components['schemas']['PlatformConnection']
type Platform = components['schemas']['PlatformInput']['platform']

const api = useApi()
const toast = useToast()

const state = ref<Connections | null>(null)
const { error, load } = usePageLoad({
  fetch: () => [api.POST('/api/ops/list_platform_connections', { body: {} })],
  apply: ([result]) => {
    state.value = result.data!
  },
  // 连接或断开后，旧状态不能再用来发起操作。
  hasData: () => false,
  onFail: () => {
    state.value = null
  }
})

onMounted(load)

const STATUS: Record<Connection['status'], { text: string, tag: string }> = {
  connected: { text: '已连接', tag: 'bg-tag-green' },
  needs_reconnect: { text: '要重新连接', tag: 'bg-tag-yellow' },
  not_connected: { text: '未连接', tag: 'bg-tag-gray' }
}

// 断开：删掉本店存的登录信息，AI 就读不了这个平台了；连回来要重新扫码或收短信，所以先确认。
const confirming = ref<Connection | null>(null)
const disconnecting = ref(false)

async function disconnect() {
  const c = confirming.value
  if (!c) return
  disconnecting.value = true
  const { error: e } = await api.POST('/api/ops/disconnect_platform', { body: { platform: c.platform as Platform } })
  disconnecting.value = false
  if (e) {
    toast.add({ title: errorText(e), color: 'error' })
    return
  }
  confirming.value = null
  toast.add({ title: `已断开${c.label}`, color: 'success' })
  await load()
}

// 截图的像素就是浏览器视口：1280x800（backend/cmd/browser/server.js）。点击坐标不能超出它。
const VIEWPORT = { width: 1280, height: 800 }
const POLL_MS = 1500
const RETRY_MS = 3000

// 登录弹窗。session 是这次登录会话；关掉弹窗不用通知后端，会话没动静 10 分钟自己关。
// error 是动作（点击、输入、完成连接）的错误，留到下一次动作；shotError 是取截图的错误，下一张截图取到就清。
const login = reactive({ open: false, label: '', session: '', shot: '', starting: false, busy: false, finishing: false, error: '', shotError: '', text: '' })
let timer: ReturnType<typeof setTimeout> | undefined
// 每次开弹窗加一，旧会话迟到的截图不往新弹窗里放。
let generation = 0
// 每发一次截图请求加一：只用最新那次的结果，先发后到的旧截图丢掉。
let shotSeq = 0

async function startLogin(c: Connection) {
  const mine = ++generation
  Object.assign(login, { open: true, label: c.label, session: '', shot: '', starting: true, busy: false, finishing: false, error: '', shotError: '', text: '' })
  const { data, error: e } = await api.POST('/api/ops/start_platform_login', { body: { platform: c.platform as Platform } })
  if (mine !== generation) return
  login.starting = false
  if (e || !data) {
    login.error = errorText(e)
    return
  }
  login.session = data.session_id
  await refreshShot()
}

// 取一张截图，然后排下一次：成功隔 1.5 秒，失败隔 3 秒再试（会话过期时提示会一直在，店主关掉重开）。
async function refreshShot() {
  clearTimeout(timer)
  const mine = generation
  if (!login.open || !login.session) return
  const seq = ++shotSeq
  const { data, error: e } = await api.POST('/api/ops/screenshot_platform_login', { body: { session_id: login.session } })
  if (mine !== generation || !login.open || seq !== shotSeq) return
  if (e || !data) {
    login.shotError = errorText(e)
  } else {
    login.shotError = ''
    login.shot = `data:image/png;base64,${data.png}`
  }
  timer = setTimeout(refreshShot, e ? RETRY_MS : POLL_MS)
}

// 转发一个动作，做完马上刷新截图，不等下一次轮询。
async function act(run: () => Promise<{ error?: unknown }>, onSuccess?: () => void) {
  if (!login.open || !login.session || login.busy || login.finishing) return
  login.busy = true
  const mine = generation
  try {
    const { error: e } = await run()
    if (mine !== generation) return
    login.error = e ? errorText(e) : ''
    if (!e) {
      onSuccess?.()
      void refreshShot()
    }
  } catch (e) {
    if (mine === generation) login.error = errorText(e)
  } finally {
    if (mine === generation) login.busy = false
  }
}

const shotImg = ref<HTMLImageElement | null>(null)

// 截图显示时可能被缩放：点击位置按图片原始尺寸换算回浏览器里的坐标，夹在视口里（点到边上也不越界）。
function clickShot(event: MouseEvent) {
  const img = shotImg.value
  if (!img || !img.naturalWidth) return
  const rect = img.getBoundingClientRect()
  if (!rect.width || !rect.height) return
  // 键盘回车/空格触发时 event.detail 为 0，默认落在画面中心；键盘用户也可用下方按键与输入框操作。
  const relX = event.detail === 0 ? rect.width / 2 : event.clientX - rect.left
  const relY = event.detail === 0 ? rect.height / 2 : event.clientY - rect.top
  const clamp = (v: number, max: number) => Math.min(Math.max(v, 0), max - 1)
  const x = clamp(Math.floor(relX * img.naturalWidth / rect.width), Math.min(img.naturalWidth, VIEWPORT.width))
  const y = clamp(Math.floor(relY * img.naturalHeight / rect.height), Math.min(img.naturalHeight, VIEWPORT.height))
  void act(() => api.POST('/api/ops/click_platform_login', { body: { session_id: login.session, x, y } }))
}

function sendText() {
  const text = login.text
  if (!text) return
  void act(() => api.POST('/api/ops/type_platform_login', { body: { session_id: login.session, text } }), () => {
    // act 已核对会话；同一会话里也可能已经开始填下一项。
    if (login.text === text) login.text = ''
  })
}

function press(key: string) {
  void act(() => api.POST('/api/ops/press_platform_login', { body: { session_id: login.session, key } }))
}

async function finishLogin() {
  const mine = generation
  login.finishing = true
  const { error: e } = await api.POST('/api/ops/finish_platform_login', { body: { session_id: login.session } })
  if (mine !== generation) return
  login.finishing = false
  if (e) {
    login.error = errorText(e)
    return
  }
  toast.add({ title: `已连接${login.label}`, color: 'success' })
  closeLogin()
  await load()
}

function closeLogin() {
  generation++
  clearTimeout(timer)
  login.open = false
}

onBeforeUnmount(() => {
  generation++
  clearTimeout(timer)
})
</script>

<template>
  <section data-setting="platform_connections" data-testid="platform-connections">
    <h2 class="sec mt-0! min-h-7">商家后台</h2>
    <p class="-mt-1 mb-2 text-meta text-muted text-pretty">连接后，AI 可以替你翻美团、点评商家后台（只看不改：不回复、不核销、不改价）。登录在这里由你自己完成，登录信息加密存在本店。</p>
    <LoadError v-if="error" title="商家后台连接加载失败" :hint="error" @retry="load()" />
    <ListSkeleton v-else-if="!state" :rows="2" />
    <template v-else>
      <p v-if="!state.enabled" class="mb-2 text-sm text-muted" data-testid="platform-disabled">{{ state.disabled_reason || '连接商家后台暂不可用' }}</p>
      <div class="divide-y divide-default border-y border-default">
        <div v-for="c in state.platforms" :key="c.platform" class="flex flex-wrap items-center gap-x-6 gap-y-1 py-3 text-sm" :data-platform="c.platform">
          <div class="min-w-0 flex-1">
            <p class="flex items-center gap-2 font-medium">
              {{ c.label }}
              <span class="tag" :class="STATUS[c.status].tag" data-testid="platform-status">{{ STATUS[c.status].text }}</span>
            </p>
            <p class="text-meta text-muted tabular-nums">
              <template v-if="c.connected_at">{{ storeDateTime(c.connected_at) }} 连接</template>
              <template v-if="c.last_ok_at"> · 上次可用 {{ storeDateTime(c.last_ok_at) }}</template>
              <template v-if="c.status === 'needs_reconnect'"> · 登录已失效，请重新连接</template>
            </p>
          </div>
          <div class="flex gap-1">
            <UButton v-if="c.status !== 'not_connected'" size="sm" color="neutral" variant="ghost" :aria-label="`断开${c.label}`" @click="confirming = c">断开</UButton>
            <UButton v-if="state.enabled" size="sm" color="neutral" variant="outline" :aria-label="`连接${c.label}`" @click="startLogin(c)">{{ c.status === 'not_connected' ? '连接' : '重新连接' }}</UButton>
          </div>
        </div>
      </div>
    </template>

    <!-- 登录弹窗不能点外面或按 Esc 关：误关就要从头扫码或收短信。 -->
    <UModal
      :open="login.open"
      :dismissible="false"
      :title="`连接${login.label}`"
      description="在截图上点击、在下面输入，照平台的提示登录；登录好后点「完成连接」。"
      :ui="{ content: 'sm:max-w-4xl' }"
      @update:open="v => { if (!v) closeLogin() }"
    >
      <template #body>
        <div class="space-y-3" data-testid="platform-login">
          <p v-if="login.error" class="text-sm text-error" data-testid="platform-login-error">{{ login.error }}</p>
          <p v-if="login.shotError" class="text-sm text-error" data-testid="platform-shot-error">画面获取失败：{{ login.shotError }}</p>
          <p v-if="login.starting" class="text-sm text-muted">正在打开登录页…</p>
          <!-- 限高按比例缩：不能用 object-contain，留白会让点击坐标换算错。 -->
          <button
            v-else-if="login.shot"
            type="button"
            aria-label="远程商家后台画面，点击定位操作；键盘用户可使用下方按键和输入框操作"
            class="mx-auto block cursor-pointer overflow-hidden rounded-md border border-default p-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary"
            :class="login.busy ? 'opacity-70' : ''"
            @click="clickShot"
          >
            <img
              ref="shotImg"
              :src="login.shot"
              alt=""
              class="block max-h-[60vh] w-auto max-w-full"
              data-testid="platform-shot"
            >
          </button>
          <form v-if="login.session" class="flex flex-wrap items-center gap-2" @submit.prevent="sendText">
            <UInput v-model="login.text" placeholder="要输入的文字，例如短信验证码" aria-label="输入到登录页" :maxlength="200" class="min-w-0 flex-1" autocomplete="off" />
            <UButton type="submit" size="sm" color="neutral" variant="outline" :disabled="!login.text || login.busy" :loading="login.busy">输入</UButton>
            <UButton size="sm" color="neutral" variant="ghost" :disabled="login.busy" @click="press('Enter')">回车</UButton>
            <UButton size="sm" color="neutral" variant="ghost" :disabled="login.busy" @click="press('Tab')">Tab</UButton>
            <UButton size="sm" color="neutral" variant="ghost" :disabled="login.busy" @click="press('Backspace')">退格</UButton>
          </form>
        </div>
      </template>
      <template #footer>
        <ModalActions @cancel="closeLogin">
          <template v-if="!login.session && !login.starting" #leading><span class="text-meta text-muted">登录页打开失败，请关闭后重新连接</span></template>
          <UButton :disabled="!login.session || login.busy" :title="login.session ? undefined : (login.starting ? '正在打开登录页' : '登录页打开失败，请关闭后重新连接')" :loading="login.finishing" @click="finishLogin">完成连接</UButton>
        </ModalActions>
      </template>
    </UModal>

    <UModal :open="!!confirming" :title="`断开${confirming?.label ?? ''}`" @update:open="v => { if (!v) confirming = null }">
      <template #body>
        <p class="text-sm">断开后 AI 读不了{{ confirming?.label }}商家后台，本店存的登录信息会删掉；要再用得重新扫码或收短信登录。</p>
      </template>
      <template #footer>
        <ModalActions cancel-label="取消" @cancel="confirming = null">
          <UButton color="error" :loading="disconnecting" @click="disconnect">断开</UButton>
        </ModalActions>
      </template>
    </UModal>
  </section>
</template>
