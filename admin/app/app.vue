<script setup lang="ts">
import { zh_cn } from '@nuxt/ui/locale'

const route = useRoute()
const { me, can } = useMe()
// 用路由器的实时路由判断，不用 useRoute()：后者要等新页面加载完才变，登录后跳首页那一下，
// 登录这边的 <NuxtPage> 会先把首页挂一遍、外壳里再挂一遍，首页的请求就各发两次。
const router = useRouter()
const isLogin = computed(() => router.currentRoute.value.path === '/login')
// 详情页（顾客档案）用自己取到的名字做顶栏标题，换页时清掉，正文滚回顶上。
const pageCrumbTitle = useState('page-crumb-title', () => '')
const scroller = useTemplateRef<HTMLElement>('scroller')
watch(() => route.path, () => {
  pageCrumbTitle.value = ''
  scroller.value?.scrollTo({ top: 0 })
})
const pageTitle = computed(() => pageCrumbTitle.value || String(route.meta.title || '今天'))

const { load: loadDrafts, reset: resetDrafts } = useDrafts()
const { load: loadReminders, reset: resetReminders } = useMyReminders()
// 待处理的数：能确认的草稿加没看过的提醒，和首页「待处理」同一口径（utils/inbox.ts）。
const { groups: inboxGroups } = useInbox()
const { reset: resetAi, open: aiOpen, ask } = useAiChat()
const { toasts } = useToast()
// 出错提示默认留 8 秒，让人有时间读清原因；调用方明确设了 duration 的不动。
watch(toasts, (list) => {
  for (const item of list) {
    if (item.color === 'error' && item.duration == null) item.duration = 8000
  }
}, { flush: 'sync' })

const visibleNav = computed(() => navItems.filter(item => !item.permission || can(item.permission)))

// 底栏四个区域：区里有看得到的页才出现；点了到这个区的第一页，规则到目录页。
const areas = computed(() => NAV_AREAS.flatMap((area) => {
  const first = visibleNav.value.find(item => item.area === area)
  return first ? [{ area, to: area === '规则' ? RULES_PATH : first.to }] : []
}))
const area = computed(() => navAreaOf(route.path))
// 顶上那条：当前区域里的几页。只有一页时底栏已经写了，不再列；规则目录的正文就是这份单子，也不列。
const siblings = computed(() => {
  const items = visibleNav.value.filter(item => item.area === area.value)
  return items.length > 1 && route.path !== RULES_PATH ? items : []
})

// 页面骨架（DESIGN.md）：今天有自己的画面，其余页面正文顶上统一一个大标题；宽度按页面元数据分两档，左边缘各页一样，换页时标题不跳。
// 铺满的画面（meta.canvas：今天、这个月）不要页边距和标题，自己占满顶条和底栏之间的整块。
const showPageHeader = computed(() => !route.meta.canvas && !route.meta.bare)
const pageFrame = computed(() => {
  if (route.meta.canvas) return 'h-full'
  const width = route.meta.width === 'narrow' ? 'max-w-[864px]' : ''
  // 工作台页顶距更小：首屏要留给排班列和收银单。
  const top = route.meta.workbench ? 'pt-2' : 'pt-4 sm:pt-8'
  const bottom = route.path === '/bookings' ? 'pb-2' : 'pb-16'
  return `w-full px-4 sm:px-8 ${top} ${bottom} ${width}`
})
const pageDescription = computed(() => String(route.meta.description || ''))

// 二级页（各张报表、顾客档案、员工详情）在标题上面放上一级的链接，点了回入口；顶条上已经有上一级时不再放。
const parentCrumb = computed(() => {
  if (siblings.value.length) return null
  if (route.path.startsWith('/reports/')) return { to: '/reports', label: '报表' }
  if (route.path.startsWith('/customers/')) return { to: '/customers', label: '顾客' }
  if (route.path.startsWith('/staff/')) return { to: '/staff', label: '员工' }
  return null
})

// 顶条窄了能横着滚：换页后把当前这项滚进来。
const pageNav = useTemplateRef<HTMLElement>('pageNav')

function revealActiveNav() {
  nextTick(() => {
    pageNav.value?.querySelector('[aria-current]')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  })
}

onMounted(revealActiveNav)
watch(() => route.path, revealActiveNav)
// 右上角的门店名；设置页改名后同一份状态跟着变。
const storeName = useState('store-name', () => '')
useHead({
  title: computed(() => storeName.value ? `${pageTitle.value} - ${storeName.value}` : pageTitle.value)
})

async function loadStore() {
  const { data } = await useApi().POST('/api/ops/get_store', { body: {} })
  storeName.value = data?.name ?? ''
}

// 全局搜索（GlobalSearch）和问 AI 面板（AiPanel）：首次打开前不挂载，减少首屏包体与初始化开销；
// 挂载后留在 DOM 里，确保状态与关闭后的回焦完整。
const searchOpen = ref(false)
const searchMounted = ref(false)
const searchReady = ref(false)
const searchRef = useTemplateRef('searchRef')
let openSearchOnReady = false

function openSearch() {
  if (searchReady.value) {
    searchOpen.value = true
    return
  }
  openSearchOnReady = true
  searchMounted.value = true
}

watch(searchOpen, (open) => {
  if (open) searchMounted.value = true
})
watch(searchRef, (instance) => {
  searchReady.value = Boolean(instance)
  if (instance && openSearchOnReady) {
    openSearchOnReady = false
    searchOpen.value = true
  }
})

// 首次打开前 GlobalSearch 尚未挂载，外壳先接住 Ctrl+K / Cmd+K；就绪后交回 UDashboardSearch 自己的快捷键切换。
defineShortcuts({
  meta_k: {
    usingInput: true,
    handler: () => {
      if (isLogin.value || searchReady.value) return
      openSearch()
    }
  }
})

const aiMounted = ref(false)
const aiReady = ref(false)
const aiRef = useTemplateRef('aiRef')
let openAiOnReady = false

function openAi() {
  if (aiReady.value) {
    aiOpen.value = true
    return
  }
  openAiOnReady = true
  aiMounted.value = true
}

// 底栏的「说一声」：打开面板并把这句话发出去；AI 正忙时 ask 会把话放进面板的输入框等人再发。
const said = ref('')
const sayBox = useTemplateRef<HTMLInputElement>('sayBox')

function say() {
  const text = said.value.trim()
  if (!text) return openAi()
  said.value = ''
  ask(text)
}

defineShortcuts({ '/': () => sayBox.value?.focus() })

watch(aiOpen, (open) => {
  if (open) aiMounted.value = true
}, { immediate: true })
watch(aiRef, (instance) => {
  aiReady.value = Boolean(instance)
  if (instance && openAiOnReady) {
    openAiOnReady = false
    aiOpen.value = true
  }
})

// 换人登录时清掉上一个人的 AI 对话和草稿，再取新登录者的草稿；搜索框自己清。
watch(() => me.value?.staff.id, (staffId) => {
  resetAi()
  resetDrafts()
  resetReminders()
  if (staffId) {
    void loadDrafts()
    void loadReminders({ quiet: true })
    void loadStore()
  }
}, { immediate: true })

// 别人起草的、门店 AI 新写的提醒也要让我看到：已登录且标签页可见时走实时 SSE 推送（<1s），每分钟轮询继续兜底。
const { urgentNotice, dismissNotice, start: startInboxStream, stop: stopInboxStream } = useInboxStream()
// 客人画面盖住顶条时，键盘别走到底下去。
const stageOpen = useState('stage-open', () => false)
let draftTimer: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  startInboxStream()
  draftTimer = setInterval(() => {
    if (me.value && document.visibilityState === 'visible') {
      void loadDrafts({ quiet: true })
      void loadReminders({ quiet: true })
    }
  }, 60_000)
})
onBeforeUnmount(() => {
  stopInboxStream()
  clearInterval(draftTimer)
})
</script>

<template>
  <UApp :locale="zh_cn" :toaster="{ position: 'bottom-center', expand: false, progress: false, max: 1, duration: 4000 }">
    <NuxtPage v-if="isLogin" />
    <!-- 外壳：顶上一条字（这个区域的几页、门店名、搜索、本人），中间是正文，底下常驻一栏（跟 AI 说一声、等你定的事、四个区域）。没有侧栏。 -->
    <div v-else class="fixed inset-0 flex flex-col bg-page" data-testid="main-panel">
      <!-- 键盘用户第一下 Tab 落在这里：跳过导航直接到正文；平时看不见，聚焦时左上角出一个深色小条。 -->
      <a href="#main" class="sr-only focus:not-sr-only focus:fixed focus:start-3 focus:top-3 focus:z-50 focus:bg-inverted focus:px-3 focus:py-2 focus:text-sm focus:text-white" data-testid="skip-link">跳到正文</a>

      <div :inert="stageOpen" class="flex h-12 shrink-0 items-center gap-4 ps-4 pe-2 sm:ps-8 sm:pe-6">
        <nav v-if="siblings.length" ref="pageNav" class="strip flex min-w-0 flex-1 items-center gap-5 overflow-x-auto" :aria-label="area ? `${area}里的页面` : '页面'" data-testid="page-nav">
          <NuxtLink
            v-for="item in siblings"
            :key="item.to"
            :to="item.to"
            class="flex min-h-8 shrink-0 items-center text-sm whitespace-nowrap"
            :class="onNavItem(item.to, route.path) ? 'font-display font-extrabold text-highlighted' : 'text-muted hover:text-default'"
            :aria-current="onNavItem(item.to, route.path) ? 'page' : undefined"
          >
            <span data-nav-label>{{ item.label }}</span>
          </NuxtLink>
        </nav>
        <div v-if="!siblings.length" class="flex-1" />
        <span data-testid="store-name" class="max-w-48 shrink-0 truncate text-meta text-muted max-md:hidden">{{ storeName }}</span>
        <button type="button" class="flex min-h-8 shrink-0 items-center gap-2 text-sm text-muted hover:text-default" data-testid="search-button" @click="openSearch">
          <UIcon name="i-lucide-search" class="size-4" aria-hidden="true" />
          <span class="max-sm:sr-only">搜索</span>
          <!-- 手机、平板上没有键盘，不提快捷键。 -->
          <kbd class="font-sans text-xs text-dimmed max-lg:hidden pointer-coarse:hidden">Ctrl K</kbd>
        </button>
        <PersonalMenu />
      </div>

      <div ref="scroller" class="min-h-0 flex-1 overflow-x-hidden overflow-y-auto" data-testid="page-scroll">
        <main id="main" tabindex="-1" class="outline-none" :class="pageFrame">
          <div
            v-if="urgentNotice"
            role="status"
            aria-live="polite"
            data-testid="urgent-inbox-notice"
            class="flex flex-wrap items-center gap-2 bg-notice px-4 py-2 text-sm text-default"
            :class="route.meta.canvas ? 'fixed inset-x-0 top-12 z-30 sm:px-8' : 'mb-4'"
          >
            <AiMark class="size-4 shrink-0" />
            <span class="tag shrink-0 bg-tag-yellow">要马上处理</span>
            <span class="min-w-0 flex-1 text-pretty">{{ urgentNotice.body }}</span>
            <UButton :to="urgentNotice.to" size="xs" color="neutral" variant="outline" data-testid="urgent-inbox-action" @click="dismissNotice">
              {{ urgentNotice.actionLabel }}
            </UButton>
            <UButton size="xs" color="neutral" variant="ghost" icon="i-lucide-x" aria-label="关闭提醒" data-testid="urgent-inbox-dismiss" @click="dismissNotice" />
          </div>
          <p v-if="parentCrumb && !route.meta.canvas" class="mb-2 text-sm text-muted">
            <NuxtLink :to="parentCrumb.to" class="tap-area inline-flex items-center gap-1 hover:text-default hover:underline" data-testid="parent-crumb"><UIcon name="i-lucide-arrow-left" class="size-4" aria-hidden="true" />{{ parentCrumb.label }}</NuxtLink>
          </p>
          <!-- 页头：标题一行，主操作靠右；工作台页（收银、预约、轮牌）的大标题只留给读屏（顶条已经写了是哪页），首屏让给下面的列。 -->
          <!-- #title-actions 给 <PageActions> 用：主操作和标题同一行、靠右；窄屏折到标题下面。工作台页用 ms-auto 把它推到右边。 -->
          <!-- 用 v-show 不用 v-if：切到首页时路由先变、旧页面后卸，v-if 会先拆掉 #title-actions、#page-description，旧页面传送过去的按钮再更新就找不到节点（Vue 报 nextSibling / emitsOptions 为 null）。 -->
          <header
            v-show="showPageHeader"
            :class="route.meta.workbench ? 'mb-0 has-[#title-actions:not(:empty)]:mb-3 has-[#page-description:not(:empty)]:mb-3' : 'mb-6'"
            data-testid="page-header"
          >
            <div class="flex flex-wrap items-center gap-x-6 gap-y-3">
              <h1 v-if="showPageHeader && route.meta.workbench" class="sr-only">{{ pageTitle }}</h1>
              <div v-else-if="showPageHeader" class="flex min-w-0 flex-1 basis-80 items-center gap-2">
                <h1 class="text-title text-balance">{{ pageTitle }}</h1>
              </div>
              <div id="title-actions" class="flex items-center gap-2 empty:hidden" :class="route.meta.workbench && 'ms-auto'" />
            </div>
            <p id="page-description" class="mt-1 text-muted text-pretty empty:hidden" data-testid="page-description"><span v-if="pageDescription">{{ pageDescription }}</span></p>
          </header>
          <NuxtPage />
        </main>
      </div>

      <footer class="z-40 flex h-16 shrink-0 items-center gap-4 bg-page px-4 sm:h-20 sm:gap-8 sm:px-8">
        <form class="flex min-w-0 items-center gap-2 md:flex-1" @submit.prevent="say">
          <!-- 只隐藏不卸载，关掉问 AI 时焦点能回到原处。 -->
          <button
            v-show="!(aiOpen && aiReady)"
            type="button"
            aria-label="问 AI"
            title="问 AI"
            data-testid="ai-fab"
            class="grid size-11 shrink-0 place-items-center hover:bg-elevated"
            @click="openAi"
          >
            <AiMark class="size-8" />
          </button>
          <input
            ref="sayBox"
            v-model="said"
            :maxlength="MAX_MESSAGE"
            class="h-11 w-full max-w-xl min-w-0 border-b-2 border-inverted bg-transparent font-display text-lead font-extralight outline-none placeholder:text-dimmed focus:border-b-4 max-md:hidden forced-colors:focus-visible:outline-2"
            placeholder="说一声，AI 去办"
            aria-label="跟 AI 说一声"
            enterkeyhint="send"
            data-testid="say-input"
          >
        </form>
        <NuxtLink to="/inbox" data-testid="inbox-nav" class="shrink-0 text-sm hover:underline" :aria-current="route.path === '/inbox' ? 'page' : undefined" :class="route.path === '/inbox' && 'underline underline-offset-4'">
          <span v-if="inboxGroups.count" data-testid="inbox-count" class="font-semibold tabular-nums">{{ inboxGroups.count }}<span class="max-sm:sr-only"> 件要处理</span></span>
          <span v-else class="text-muted">待处理</span>
        </NuxtLink>
        <nav class="flex items-baseline gap-4 max-md:ms-auto sm:gap-6" aria-label="区域" data-testid="area-nav">
          <NuxtLink
            v-for="entry in areas"
            :key="entry.area"
            :to="entry.to"
            class="inline-flex min-h-8 items-center font-display whitespace-nowrap"
            :class="entry.area === area ? 'text-lead font-extrabold' : 'text-base text-muted hover:text-default'"
            :aria-current="entry.area === area ? 'true' : undefined"
          >{{ entry.area }}</NuxtLink>
        </nav>
      </footer>

      <LazyGlobalSearch v-if="searchMounted" ref="searchRef" v-model:open="searchOpen" />

      <LazyAiPanel v-if="aiMounted" ref="aiRef" />
    </div>
  </UApp>
</template>

<style scoped>
/* 顶条能横着滚，但不露滚动条。 */
.strip {
  scrollbar-width: none;
}
.strip::-webkit-scrollbar {
  display: none;
}
</style>
