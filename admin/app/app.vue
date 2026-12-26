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
// 每个项目是什么颜色，全站的色块共用这一份；AI 改了项目就重读。
const { load: loadItemKinds } = useItemKinds()
onDataChanged(['catalog'], () => void loadItemKinds())
const { reset: resetAi, open: aiOpen, ask } = useAiChat()
const { toasts } = useToast()
// 出错提示默认留 8 秒，让人有时间读清原因；调用方明确设了 duration 的不动。
watch(toasts, (list) => {
  for (const item of list) {
    if (item.color === 'error' && item.duration == null) item.duration = 8000
  }
}, { flush: 'sync' })

const visibleNav = computed(() => navItems.filter(item => !item.permission || can(item.permission)))

// 手机底栏的区域：区里有看得到的页才出现；点了到这个区的第一页，规则到目录页。
const areas = computed(() => NAV_AREAS.flatMap((area) => {
  const first = visibleNav.value.find(item => item.area === area)
  return first ? [{ area, to: area === '规则' ? RULES_PATH : first.to }] : []
}))
const area = computed(() => navAreaOf(route.path))
// 同一区域的几页横着列一条：手机上在顶条，电脑上只有规则下面的页列（别的页侧栏里都有）。
// 只有一页时不列；规则目录的正文就是这份单子，也不列。
const siblings = computed(() => {
  if (!phone.value && area.value !== '规则') return []
  const items = visibleNav.value.filter(item => item.area === area.value)
  return items.length > 1 && route.path !== RULES_PATH ? items : []
})

// 页面骨架（DESIGN.md）：今天有自己的画面，其余页面正文顶上统一一个大标题；宽度各页一样铺满页边距，换页时标题和右上按钮不跳。
// 铺满的画面（meta.canvas：今天、这个月）不要页边距和标题，自己占满输入框上面的整块。
const showPageHeader = computed(() => !route.meta.canvas && !route.meta.bare)
const pageFrame = computed(() => {
  if (route.meta.canvas) return 'h-full'
  const top = phone.value ? (titleInBar.value ? 'pt-2' : 'pt-4') : 'pt-7'
  const bottom = phone.value ? 'pb-6' : route.path === '/bookings' ? 'pb-2' : 'pb-16'
  return `w-full px-(--gutter) ${top} ${bottom}`
})
const pageDescription = computed(() => String(route.meta.description || ''))

// 二级页（各张报表、顾客档案、员工详情）在标题上面放上一级的链接，点了回入口。
const parentCrumb = computed(() => {
  if (route.path.startsWith('/reports/')) return { to: '/reports', label: '报表' }
  if (route.path.startsWith('/customers/')) return { to: '/customers', label: '顾客' }
  if (route.path.startsWith('/staff/')) return { to: '/staff', label: '员工' }
  return null
})

// 手机（DESIGN.md「手机」）：底栏五格，规则收进右上角菜单；二级页和规则下面的页，顶条换成返回键加标题。
const phone = usePhone()
const detail = usePhoneDetail()
const phoneAreas = computed(() => areas.value.filter(entry => entry.area !== '规则'))
const phoneBack = computed(() => {
  if (!phone.value) return null
  const item = visibleNav.value.find(entry => entry.to !== '/' && route.path.startsWith(`${entry.to}/`) && entry.to !== '/settings')
  if (item) return { to: item.to, label: item.label }
  return area.value === '规则' && route.path !== RULES_PATH ? { to: RULES_PATH, label: '规则' } : null
})
// 正文顶上本来有大标题的页，标题挪进顶条，正文里只留给读屏；顾客、员工详情自己有大名字，顶条只写回哪里。
const titleInBar = computed(() => phone.value && showPageHeader.value && (!!phoneBack.value || !siblings.value.length))
// 底栏五格是等宽的，只有当前这格是浅灰底、加粗。
const TAB = 'relative flex min-w-0 flex-1 flex-col items-center justify-center gap-1 text-xs'
const tabClass = (current: boolean) => [TAB, 'm-1 rounded-card', current ? 'bg-picked font-semibold text-picked-text' : 'text-muted']

// 这条窄了能横着滚：换页后把当前这项滚进来。
const pageNav = useTemplateRef<HTMLElement>('pageNav')

function revealActiveNav() {
  nextTick(() => {
    pageNav.value?.querySelector('[aria-current]')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  })
}

onMounted(revealActiveNav)
watch(() => route.path, revealActiveNav)
// 窗口标题和个人菜单里的门店名；设置页改名后同一份状态跟着变。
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

// 底部输入框：打开面板并把这句话发出去；AI 正忙时 ask 会把话放进面板的输入框等人再发。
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
    void loadItemKinds()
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
    <!-- 外壳：左边侧栏，右边正文，正文下面常驻一个输入框（交给 AI、搜索）。手机上没有侧栏，换成顶条和底栏五格。 -->
    <div v-else class="fixed inset-0 flex bg-page" data-testid="main-panel">
      <!-- 键盘用户第一下 Tab 落在这里：跳过导航直接到正文；平时看不见，聚焦时左上角出一个深色小条。 -->
      <a href="#main" class="sr-only focus:not-sr-only focus:fixed focus:start-3 focus:top-3 focus:z-50 focus:rounded-md focus:bg-inverted focus:px-3 focus:py-2 focus:text-sm focus:text-white" data-testid="skip-link">跳到正文</a>

      <SideNav v-if="!phone" :items="visibleNav" :count="inboxGroups.count" :inert="stageOpen" />

      <div class="flex min-w-0 flex-1 flex-col">
        <div v-if="phone" :inert="stageOpen" class="flex h-12 shrink-0 items-center ps-4 pe-2">
          <button v-if="detail" type="button" class="-ms-2 flex min-h-11 min-w-0 flex-1 items-center gap-2 px-2 text-left text-sm font-semibold" data-testid="phone-back" @click="detail.back()">
            <UIcon name="i-lucide-arrow-left" class="size-5 shrink-0" aria-hidden="true" /><span class="truncate">{{ detail.label }}</span>
          </button>
          <template v-else>
            <NuxtLink v-if="phoneBack" :to="phoneBack.to" class="-ms-2 flex min-h-11 min-w-11 shrink-0 items-center gap-2 px-2 text-sm font-semibold" :aria-label="`返回${phoneBack.label}`" data-testid="parent-crumb">
              <UIcon name="i-lucide-arrow-left" class="size-5 shrink-0" aria-hidden="true" /><span v-if="!titleInBar">{{ phoneBack.label }}</span>
            </NuxtLink>
            <!-- 正文里的 h1 只留给读屏，这里是给眼睛看的同一个标题。 -->
            <span v-if="titleInBar" class="min-w-0 flex-1 truncate text-lead font-semibold" aria-hidden="true" data-testid="phone-title">{{ pageTitle }}</span>
            <nav v-else-if="siblings.length && !phoneBack" ref="pageNav" class="strip -ms-2 flex min-w-0 flex-1 items-center overflow-x-auto" :aria-label="area ? `${area}里的页面` : '页面'" data-testid="page-nav">
              <NuxtLink
                v-for="item in siblings"
                :key="item.to"
                :to="item.to"
                class="flex min-h-11 shrink-0 items-center px-2 text-sm whitespace-nowrap"
                :class="onNavItem(item.to, route.path) ? 'font-semibold text-highlighted' : 'text-muted'"
                :aria-current="onNavItem(item.to, route.path) ? 'page' : undefined"
              >
                <span data-nav-label>{{ item.label }}</span>
              </NuxtLink>
            </nav>
            <div v-else class="flex-1" />
          </template>
          <button type="button" class="grid size-11 shrink-0 place-items-center rounded-md hover:bg-hover" aria-label="搜索" title="搜索（Ctrl K）" data-testid="search-button" @click="openSearch">
            <UIcon name="i-lucide-search" class="size-5" aria-hidden="true" />
          </button>
          <PersonalMenu />
        </div>

        <!-- 紧急提醒自己占一行，不压住下面的画面。 -->
        <div v-if="urgentNotice" role="status" aria-live="polite" data-testid="urgent-inbox-notice" class="flex shrink-0 flex-wrap items-center gap-2 bg-notice px-(--gutter) py-2 text-sm text-default">
          <AiMark class="size-5 shrink-0" />
          <span class="tag shrink-0 bg-tag-red">紧急</span>
          <span class="min-w-0 flex-1 text-pretty">{{ urgentNotice.body }}</span>
          <UButton :to="urgentNotice.to" size="xs" color="neutral" variant="ghost" class="bg-page" data-testid="urgent-inbox-action" @click="dismissNotice">
            {{ urgentNotice.actionLabel }}
          </UButton>
          <UButton size="xs" color="neutral" variant="ghost" icon="i-lucide-x" aria-label="关闭提醒" data-testid="urgent-inbox-dismiss" @click="dismissNotice" />
        </div>

        <div ref="scroller" class="min-h-0 flex-1 overflow-x-hidden overflow-y-auto" data-testid="page-scroll">
          <main id="main" tabindex="-1" class="outline-none" :class="pageFrame">
            <nav v-if="!phone && siblings.length" ref="pageNav" class="strip mb-5 flex items-center gap-5 overflow-x-auto" aria-label="规则里的页面" data-testid="page-nav">
              <NuxtLink
                v-for="item in siblings"
                :key="item.to"
                :to="item.to"
                class="flex min-h-7 shrink-0 items-center text-meta whitespace-nowrap"
                :class="onNavItem(item.to, route.path) ? 'font-medium text-highlighted' : 'text-muted hover:text-default'"
                :aria-current="onNavItem(item.to, route.path) ? 'page' : undefined"
              >
                <span data-nav-label>{{ item.label }}</span>
              </NuxtLink>
            </nav>
            <p v-if="parentCrumb && !phoneBack && !route.meta.canvas" class="mb-2 text-meta text-muted">
              <NuxtLink :to="parentCrumb.to" class="tap-area inline-flex items-center gap-1 hover:text-default" data-testid="parent-crumb"><UIcon name="i-lucide-chevron-left" class="size-4" aria-hidden="true" />{{ parentCrumb.label }}</NuxtLink>
            </p>
            <!-- 页头：标题一行，主操作靠右。 -->
            <!-- #title-actions 给 <PageActions> 用：主操作和标题同一行、靠右；窄屏折到标题下面。 -->
            <!-- 用 v-show 不用 v-if：切到首页时路由先变、旧页面后卸，v-if 会先拆掉 #title-actions，旧页面传送过去的按钮再更新就找不到节点（Vue 报 nextSibling / emitsOptions 为 null）。 -->
            <header
              v-show="showPageHeader"
              :class="titleInBar ? 'mb-0 has-[#title-actions:not(:empty)]:mb-3' : 'mb-6'"
              data-testid="page-header"
            >
              <div class="flex flex-wrap items-center gap-x-6 gap-y-3">
                <h1 v-if="showPageHeader && titleInBar" class="sr-only">{{ pageTitle }}</h1>
                <div v-else-if="showPageHeader" class="flex min-w-0 flex-1 basis-80 items-center gap-2">
                  <h1 class="text-title text-balance">{{ pageTitle }}</h1>
                  <!-- 报表的统计口径不铺在页面上，点图标看。 -->
                  <UPopover v-if="pageDescription" :content="{ align: 'start' }">
                    <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-info" class="text-muted" aria-label="统计口径" data-testid="page-basis" />
                    <template #content>
                      <p class="max-w-xs p-3 text-sm text-pretty" data-testid="page-basis-text">{{ pageDescription }}</p>
                    </template>
                  </UPopover>
                </div>
                <div id="title-actions" class="flex items-center gap-2 empty:hidden" :class="titleInBar && 'ms-auto'" />
              </div>
            </header>
            <NuxtPage />
          </main>
        </div>

        <!-- 手机上每页的主按钮都在这一条（<PrimaryAction>），收银的「待收」和「结账」也在这里；空着就不占地方。 -->
        <div id="phone-action" class="phone-action flex shrink-0 flex-wrap items-center gap-x-3 bg-page px-4 py-2 empty:hidden sm:hidden" data-testid="phone-action" />

        <nav v-if="phone" v-show="!detail" class="z-40 flex h-16 shrink-0 border-t border-default bg-page" aria-label="区域" data-testid="phone-nav">
          <template v-for="(entry, index) in phoneAreas" :key="entry.area">
            <!-- 问 AI 在正中；区域少的人（看不到顾客、生意）它跟着往前。 -->
            <button v-if="index === Math.ceil(phoneAreas.length / 2)" type="button" :class="[tabClass(false), aiOpen && aiReady && 'invisible']" aria-label="问 AI" data-testid="ai-fab" @click="openAi">
              <AiMark class="size-6" />问 AI
            </button>
            <NuxtLink :to="entry.to" :class="tabClass(entry.area === area)" :aria-current="entry.area === area ? 'true' : undefined">
              <UIcon :name="AREA_ICONS[entry.area]" class="size-6" aria-hidden="true" />{{ entry.area }}
            </NuxtLink>
          </template>
          <button v-if="phoneAreas.length < 2" type="button" :class="[tabClass(false), aiOpen && aiReady && 'invisible']" aria-label="问 AI" data-testid="ai-fab" @click="openAi">
            <AiMark class="size-6" />问 AI
          </button>
          <NuxtLink to="/inbox" data-testid="inbox-nav" :class="tabClass(route.path === '/inbox')" :aria-current="route.path === '/inbox' ? 'page' : undefined">
            <span class="relative">
              <UIcon :name="INBOX_ICON" class="block size-6" aria-hidden="true" />
              <span v-if="inboxGroups.count" data-testid="inbox-count" class="absolute -top-1 left-4 grid h-4 min-w-4 place-items-center rounded-tick bg-inverted px-1 text-xs leading-none font-semibold text-inverted tabular-nums">{{ inboxGroups.count }}<span class="sr-only"> 件待处理</span></span>
            </span>
            待处理
          </NuxtLink>
        </nav>

        <!-- 客人画面从侧栏右边盖到这一条上沿，所以高度用同一个 --dock。 -->
        <footer v-else class="z-40 flex h-(--dock) shrink-0 justify-center bg-page px-(--gutter) pt-2">
          <form class="flex h-11 w-full max-w-130 items-center gap-1 rounded-full bg-page ps-2 pe-2 shadow-dock has-[input:focus]:outline-1 has-[input:focus]:outline-inverted" data-testid="say-form" @submit.prevent="say">
            <!-- 只隐藏不卸载，关掉问 AI 时焦点能回到原处。 -->
            <button
              type="button"
              aria-label="问 AI"
              title="问 AI"
              data-testid="ai-fab"
              class="grid size-8 shrink-0 place-items-center rounded-full hover:bg-fill"
              :class="aiOpen && aiReady && 'invisible'"
              @click="openAi"
            >
              <AiMark class="size-6" />
            </button>
            <input
              ref="sayBox"
              v-model="said"
              :maxlength="MAX_MESSAGE"
              class="h-full min-w-0 flex-1 bg-transparent px-1 text-sm outline-none placeholder:text-dimmed"
              placeholder="输入指令，交给 AI"
              aria-label="向 AI 发送指令"
              enterkeyhint="send"
              autocomplete="off"
              data-testid="say-input"
            >
            <button type="button" class="grid size-8 shrink-0 place-items-center rounded-full text-muted hover:bg-fill hover:text-default" aria-label="搜索" title="搜索（Ctrl K）" data-testid="search-button" @click="openSearch">
              <UIcon name="i-lucide-search" class="size-4.5" aria-hidden="true" />
            </button>
            <button type="submit" class="grid size-8 shrink-0 place-items-center rounded-full bg-inverted text-inverted hover:bg-ink-soft disabled:bg-accented" aria-label="发送" :disabled="!said.trim()">
              <UIcon name="i-lucide-arrow-up" class="size-4.5" aria-hidden="true" />
            </button>
          </form>
        </footer>
      </div>

      <LazyGlobalSearch v-if="searchMounted" ref="searchRef" v-model:open="searchOpen" />

      <LazyAiPanel v-if="aiMounted" ref="aiRef" />
    </div>
  </UApp>
</template>

<style scoped>
/* 同一区域的几页能横着滚，但不露滚动条：右边还有页时末尾淡出，滚到头就不淡；一屏放得下时时间线不动，也不淡。
   停靠时让开淡出的那一段，当前这项不会落在里面。 */
@property --strip-fade {
  syntax: '<length>';
  inherits: false;
  initial-value: 0px;
}
.strip {
  scrollbar-width: none;
  scroll-padding-inline-end: 24px;
  mask-image: linear-gradient(to left, transparent, black var(--strip-fade));
  animation: strip-fade linear;
  animation-timeline: scroll(self inline);
}
@keyframes strip-fade {
  0%, 80% { --strip-fade: 24px; }
  100% { --strip-fade: 0px; }
}
.strip::-webkit-scrollbar {
  display: none;
}

/* 手机主按钮：够高，铺满一条；一条里有两个时平分。 */
.phone-action > :deep(:is(a, button)) {
  flex: 1;
  justify-content: center;
  min-height: 3rem;
  font-size: 15px;
}
</style>
