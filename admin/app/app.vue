<script setup lang="ts">
import { zh_cn } from '@nuxt/ui/locale'

const route = useRoute()
const { me, can } = useMe()
// 用路由器的实时路由判断，不用 useRoute()：后者要等新页面加载完才变，登录后跳首页那一下，
// 登录这边的 <NuxtPage> 会先把首页挂一遍、外壳里再挂一遍，首页的请求就各发两次。
const router = useRouter()
const isLogin = computed(() => router.currentRoute.value.path === '/login')
const sidebarCollapsed = ref(false)
// 工作台页（收银、预约、轮牌）在窄于 1280 的屏（平板横放）上自动收起侧栏，宽度让给列和单（设计审查 P1-8）。
// 只放回自己收起的：收起时记一笔（侧栏收没收 Nuxt UI 记在 cookie 里，要跨刷新、跨登录，这一笔也记在本机），
// 离开工作台页、屏变宽时有这一笔才展开；本来就收着的（手动收的）不记，也就不去展开。手动展开照旧能展开。
const AUTO_COLLAPSED_KEY = 'sidebar-auto-collapsed'
const narrowScreen = ref(false)
const autoCollapse = computed(() => narrowScreen.value && Boolean(route.meta.workbench))

function syncSidebar() {
  // 登录页上没有侧栏，改了也记不进 cookie；回到外壳时再定。
  if (isLogin.value) return
  if (autoCollapse.value) {
    if (sidebarCollapsed.value) return
    sidebarCollapsed.value = true
    localStorage.setItem(AUTO_COLLAPSED_KEY, '1')
  } else if (localStorage.getItem(AUTO_COLLAPSED_KEY)) {
    localStorage.removeItem(AUTO_COLLAPSED_KEY)
    sidebarCollapsed.value = false
  }
}

let narrowQuery: MediaQueryList | undefined

function onNarrowChange(event: MediaQueryListEvent) {
  narrowScreen.value = event.matches
}

// 侧栏收起后，桌面端鼠标移到窗口最左边缘或悬停在展开按钮上时临时浮出（照 Notion，DESIGN.md 外壳）；
// 只响应鼠标（pointerType === 'mouse'），避免平板触屏误触；个人菜单打开期间不自动收回。
const sidebarPeeking = ref(false)
const personalMenuOpen = ref(false)
const peekHovered = ref(false)
let peekTimer: ReturnType<typeof setTimeout> | undefined

function cancelPeekClose() {
  if (peekTimer) {
    clearTimeout(peekTimer)
    peekTimer = undefined
  }
}

function closePeekImmediate() {
  cancelPeekClose()
  peekHovered.value = false
  sidebarPeeking.value = false
}

function schedulePeekClose() {
  cancelPeekClose()
  peekTimer = setTimeout(() => {
    if (!personalMenuOpen.value && !peekHovered.value) sidebarPeeking.value = false
  }, 180)
}

function onPeekPointerEnter(event: PointerEvent) {
  if (event.pointerType !== 'mouse' || !sidebarCollapsed.value) return
  peekHovered.value = true
  cancelPeekClose()
  sidebarPeeking.value = true
}

function onPeekPointerLeave(event: PointerEvent) {
  if (event.pointerType !== 'mouse' || !sidebarPeeking.value) return
  peekHovered.value = false
  schedulePeekClose()
}

function onPeekKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape' && sidebarPeeking.value && !personalMenuOpen.value) {
    closePeekImmediate()
  }
}

onMounted(() => {
  narrowQuery = window.matchMedia('(max-width: 1279.98px)')
  narrowScreen.value = narrowQuery.matches
  narrowQuery.addEventListener('change', onNarrowChange)
  window.addEventListener('keydown', onPeekKeydown)
  // 侧栏挂上、从 cookie 读完收没收以后再定。
  nextTick(syncSidebar)
})
onBeforeUnmount(() => {
  narrowQuery?.removeEventListener('change', onNarrowChange)
  window.removeEventListener('keydown', onPeekKeydown)
  cancelPeekClose()
})
watch(autoCollapse, syncSidebar)
// 展开过（手动展开也算）就当自动收起已经撤销，之后再手动收起的，离开工作台页也不去展开。
watch(sidebarCollapsed, (collapsed) => {
  if (!collapsed) localStorage.removeItem(AUTO_COLLAPSED_KEY)
  closePeekImmediate()
})
watch(personalMenuOpen, (open) => {
  if (!open && sidebarPeeking.value && !peekHovered.value) schedulePeekClose()
})
// 退出、登录过期后回到外壳（侧栏重新挂上）时也定一次。
watch(isLogin, (login) => {
  if (!login) nextTick(syncSidebar)
})
// 详情页（顾客档案）用自己取到的名字做顶栏标题，换页时清掉；从浮出侧栏点链接换页后立即收回浮出。
const pageCrumbTitle = useState('page-crumb-title', () => '')
watch(() => route.fullPath, () => {
  closePeekImmediate()
})
watch(() => route.path, () => {
  pageCrumbTitle.value = ''
})
const pageTitle = computed(() => pageCrumbTitle.value || String(route.meta.title || '首页'))

const { load: loadDrafts, reset: resetDrafts } = useDrafts()
const { load: loadReminders, reset: resetReminders } = useMyReminders()
// 待处理的数：能确认的草稿加没看过的提醒，和首页「待处理」卡同一口径（utils/inbox.ts）。
const { groups: inboxGroups } = useInbox()
const { reset: resetAi, open: aiOpen } = useAiChat()
const { toasts } = useToast()
// 出错提示默认留 8 秒，让人有时间读清原因；调用方明确设了 duration 的不动。
watch(toasts, (list) => {
  for (const item of list) {
    if (item.color === 'error' && item.duration == null) item.duration = 8000
  }
}, { flush: 'sync' })

const visibleNav = computed(() => navItems.filter(item => !item.permission || can(item.permission)))

// 侧栏分组：组名只在组里有可见项时出现。
const navGroups = computed(() => {
  const groups: { label: string, items: typeof navItems }[] = []
  for (const item of visibleNav.value) {
    const last = groups.at(-1)
    if (last && last.label === item.group) last.items.push(item)
    else groups.push({ label: item.group, items: [item] })
  }
  return groups
})

// 配置类分组默认收起（DESIGN.md 侧栏）：当前页所在的组总是展开；用户点开、收起的选择记在本机。
const FOLD_KEY = 'salon-nav-folded'
const folded = ref<string[]>(['项目与卡', '设置'])
onMounted(() => {
  try {
    const saved = JSON.parse(localStorage.getItem(FOLD_KEY) ?? 'null')
    if (Array.isArray(saved)) folded.value = saved.filter(v => typeof v === 'string')
  } catch { /* 本机记录坏了就用默认 */ }
})

// 当前页所在的分组总是展开，收不起来。
function holdsActive(group: { label: string, items: typeof navItems }) {
  return group.items.some(item => isActive(item.to))
}

function groupOpen(group: { label: string, items: typeof navItems }) {
  return !folded.value.includes(group.label) || holdsActive(group)
}

function toggleGroup(group: { label: string, items: typeof navItems }) {
  if (holdsActive(group)) return
  const rest = folded.value.filter(label => label !== group.label)
  folded.value = groupOpen(group) ? [...rest, group.label] : rest
  localStorage.setItem(FOLD_KEY, JSON.stringify(folded.value))
}

function isActive(to: string) {
  return to === '/' ? route.path === '/' : route.path.startsWith(to)
}

// 页面骨架（DESIGN.md）：首页有自己的问候，其余页面正文顶上统一一个大标题；宽度按页面元数据分档，但左边缘各页一样，换页时标题不跳。
const showPageHeader = computed(() => route.path !== '/' && !route.meta.bare)
// 大屏底部留出右下角 AI 按钮的位置；工作台页靠面板和预约格子自己的底部留白。
const pageWidth = computed(() => [
  route.meta.width === 'narrow' ? 'w-full max-w-[800px]' : 'w-full',
  route.meta.workbench ? '' : 'lg:pb-16'
])
// 宽度只有两档（DESIGN.md）：铺满，或 width: 'narrow' 的 800 窄栏。大屏左边一律留 96px、右边一律留 48px，
// 各页标题对齐、右边缘也对齐，不再给宽表单开一档。工作台页顶距收到 16：首屏要留给排班列和收银单。
const panelBody = computed(() => {
  const top = route.meta.workbench ? 'sm:pt-4' : 'sm:pt-10'
  // 预约页的网格自带底部留白并占满视口高度，外层不再叠 96px 底距，避免出现内外双滚动条。
  const bottom = route.path === '/bookings' ? 'pb-4 sm:pb-6' : 'pb-16 sm:pb-24'
  // 桌面端右侧留 80px 给右下角「问 AI」浮钮让道，表格/列表最右列不再被圆钮压住。
  return `px-4 pt-5 ${bottom} sm:px-12 lg:pe-20 xl:ps-24 ${top}`
})
const pageDescription = computed(() => String(route.meta.description || ''))

const pageIcon = computed(() => {
  if (route.path === '/inbox') return INBOX_ICON
  if (route.path === '/forbidden') return 'i-lucide-shield-alert'
  return navItems.find(item => isActive(item.to))?.icon ?? ''
})
// 二级页（各张报表、顾客档案、员工详情）在顶栏前面放上一级的链接，点了回入口。
const parentCrumb = computed(() => {
  if (route.path.startsWith('/reports/')) return { to: '/reports', label: '报表' }
  if (route.path.startsWith('/customers/')) return { to: '/customers', label: '顾客' }
  if (route.path.startsWith('/staff/')) return { to: '/staff', label: '员工' }
  return null
})

// 侧栏滚动区：进入或切换页面后，把高亮项滚进可视区，免得底部的「设置」被固定个人栏挡住。
const sidebarNav = useTemplateRef<HTMLElement>('sidebarNav')

function revealActiveNav() {
  nextTick(() => {
    sidebarNav.value?.querySelector('.side-on')?.scrollIntoView({ block: 'nearest' })
  })
}

onMounted(revealActiveNav)
watch(() => route.path, revealActiveNav)
// 侧栏顶上的门店名，第一个字做标志；设置页改名后同一份状态跟着变。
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
    <!-- 外壳照原型 J：暖灰侧栏（门店名、搜索、待处理、分组导航、本人），一行顶栏（面包屑、首页切换）。 -->
    <UDashboardGroup v-else unit="rem" storage-key="salon-dashboard">
      <!-- 键盘用户第一下 Tab 落在这里：跳过侧栏十几个链接直接到正文；平时看不见，聚焦时左上角出一个墨色小条。 -->
      <a href="#main" class="sr-only focus:not-sr-only focus:fixed focus:start-3 focus:top-3 focus:z-50 focus:rounded-md focus:bg-inverted focus:px-3 focus:py-2 focus:text-sm focus:text-white" data-testid="skip-link">跳到正文</a>
      <!-- 侧栏收起后，桌面端鼠标移到窗口最左边缘时临时浮出侧栏。 -->
      <div
        v-if="sidebarCollapsed"
        data-testid="sidebar-peek-zone"
        class="fixed top-[45px] bottom-0 left-0 z-30 hidden w-3 lg:block"
        @pointerenter="onPeekPointerEnter"
        @pointerleave="onPeekPointerLeave"
      />
      <UDashboardSidebar
        v-model:collapsed="sidebarCollapsed"
        collapsible
        :default-size="15"
        :min-size="13"
        :max-size="20"
        :collapsed-size="0"
        :inert="sidebarCollapsed && !sidebarPeeking"
        :data-peeking="sidebarCollapsed && sidebarPeeking ? 'true' : undefined"
        class="bg-side"
        :ui="{
          root: sidebarCollapsed
            ? (sidebarPeeking
              ? 'fixed top-[45px] bottom-3 left-2 z-40 min-h-0 min-w-0 rounded-card border-e-0 shadow-lift side-peek'
              : 'min-w-0 overflow-hidden border-e-0 invisible pointer-events-none')
            : 'min-w-0',
          header: 'h-[45px] px-2 py-0',
          body: 'side-scroll gap-px px-2 py-0 text-muted',
          footer: 'px-2 pb-3 pt-2'
        }"
        @pointerenter="onPeekPointerEnter"
        @pointerleave="onPeekPointerLeave"
      >
        <template #header="{ collapsed }">
          <div class="flex h-full w-full min-w-0 items-center gap-2 px-2 font-semibold">
            <span class="grid size-[22px] shrink-0 place-items-center rounded-md bg-inverted text-xs text-white" aria-hidden="true">{{ storeName.slice(0, 1) || '店' }}</span>
            <span data-testid="store-name" class="min-w-0 flex-1 truncate">{{ storeName }}</span>
            <UDashboardSidebarCollapse
              v-if="!collapsed"
              data-testid="sidebar-collapse"
              icon="i-lucide-panel-left"
              aria-label="收起侧栏"
              size="sm"
              class="-me-1 shrink-0 font-normal text-muted"
            />
          </div>
        </template>

        <template #default>
          <button
            type="button"
            class="side-item text-default"
            data-testid="search-button"
            @click="openSearch"
          >
            <UIcon name="i-lucide-search" class="side-icon" aria-hidden="true" />
            <span class="truncate">搜索</span>
            <!-- 手机、平板上没有键盘，不提快捷键。 -->
            <kbd class="ms-auto font-mono text-xs text-muted pointer-coarse:hidden">Ctrl K</kbd>
          </button>
          <NuxtLink
            to="/inbox"
            data-testid="inbox-nav"
            class="side-item"
            :class="isActive('/inbox') ? 'side-on' : ''"
            :aria-current="isActive('/inbox') ? 'page' : undefined"
          >
            <UIcon :name="INBOX_ICON" class="side-icon" aria-hidden="true" />
            <span>待处理</span>
            <span v-if="inboxGroups.count" data-testid="inbox-count" class="ms-auto text-xs tabular-nums" :class="isActive('/inbox') ? 'text-toned' : 'text-muted'">{{ inboxGroups.count }}<span class="sr-only"> 件要处理</span></span>
          </NuxtLink>

          <nav ref="sidebarNav" data-testid="sidebar-nav" aria-label="主导航" class="flex flex-col gap-px">
            <template v-for="group in navGroups" :key="group.label">
              <button
                type="button"
                class="group/fold flex items-center gap-1 rounded-md px-2 pt-4 pb-1 text-start text-xs font-medium text-muted hover:text-default"
                :class="holdsActive(group) ? 'cursor-default' : ''"
                :aria-expanded="groupOpen(group)"
                :aria-disabled="holdsActive(group) || undefined"
                data-testid="nav-group"
                @click="toggleGroup(group)"
              >
                {{ group.label }}
                <UIcon
                  v-if="!holdsActive(group)"
                  name="i-lucide-chevron-right"
                  class="size-3.5 transition-transform"
                  :class="groupOpen(group) ? 'rotate-90 opacity-0 group-hover/fold:opacity-100 group-focus-visible/fold:opacity-100 any-pointer-coarse:opacity-100' : ''"
                  aria-hidden="true"
                />
              </button>
              <NuxtLink
                v-for="item in group.items"
                v-show="groupOpen(group)"
                :key="item.to"
                :to="item.to"
                class="side-item"
                :class="isActive(item.to) ? 'side-on' : ''"
                :aria-current="isActive(item.to) ? 'page' : undefined"
              >
                <UIcon :name="item.icon" class="side-icon" aria-hidden="true" />
                <span data-nav-label>{{ item.label }}</span>
              </NuxtLink>
            </template>
          </nav>
        </template>

        <template #footer>
          <PersonalMenu v-model:menu-open="personalMenuOpen" />
        </template>
      </UDashboardSidebar>

      <UDashboardPanel data-testid="main-panel" class="bg-page" :ui="{ body: panelBody }">
        <template #header>
          <UDashboardNavbar :ui="{ root: 'h-[45px] border-b-0 px-3 sm:px-3' }">
            <template #left>
              <!-- 侧栏展开时收起按钮在门店名右边；收起后侧栏彻底隐藏，展开按钮回到顶栏最左边，悬停可临时浮出侧栏（照 Notion，DESIGN.md 外壳）。 -->
              <UDashboardSidebarCollapse
                v-if="sidebarCollapsed"
                data-testid="sidebar-collapse"
                icon="i-lucide-panel-left"
                aria-label="展开侧栏"
                size="sm"
                class="me-0.5 shrink-0 text-muted"
                @pointerenter="onPeekPointerEnter"
                @pointerleave="onPeekPointerLeave"
              />
              <p class="flex min-w-0 items-center gap-1 rounded-md px-2 py-0.5 text-sm text-muted">
                <UIcon v-if="pageIcon" :name="pageIcon" class="size-4 shrink-0" aria-hidden="true" />
                <template v-if="parentCrumb">
                  <NuxtLink :to="parentCrumb.to" class="tap-area inline-flex min-h-6 items-center rounded-md px-1 hover:text-default hover:underline" data-testid="parent-crumb">{{ parentCrumb.label }}</NuxtLink>
                  <span class="text-dimmed" aria-hidden="true">/</span>
                </template>
                <span class="truncate">{{ pageTitle }}</span>
              </p>
            </template>
            <template #right>
              <!-- 窄屏放在顶栏：滚动时也不会挡住设置、权限等靠右的操作。大屏仍在右下角。
                   同一颗按钮只隐藏不卸载，关掉问 AI 时焦点能回到原处。 -->
              <button
                v-show="!(aiOpen && aiReady)"
                type="button"
                aria-label="问 AI"
                title="问 AI"
                data-testid="ai-fab"
                class="grid size-11 place-items-center rounded-full text-default transition-colors hover:bg-side lg:fixed lg:right-4 lg:bottom-4 lg:z-30 lg:size-11 lg:bg-white lg:shadow-lift"
                @click="openAi"
              >
                <AiMark class="size-7 lg:size-8" />
              </button>
            </template>
          </UDashboardNavbar>
        </template>
        <template #body>
          <main id="main" tabindex="-1" class="outline-none" :class="pageWidth">
            <div
              v-if="urgentNotice"
              role="status"
              aria-live="polite"
              data-testid="urgent-inbox-notice"
              class="mb-4 flex flex-wrap items-center gap-2 rounded-card bg-notice px-4 py-2 text-sm text-default"
            >
              <AiMark class="size-4 shrink-0" />
              <span class="tag shrink-0 bg-tag-yellow">要马上处理</span>
              <span class="min-w-0 flex-1 text-pretty">{{ urgentNotice.body }}</span>
              <UButton
                :to="urgentNotice.to"
                size="xs"
                color="neutral"
                variant="outline"
                data-testid="urgent-inbox-action"
                @click="dismissNotice"
              >
                {{ urgentNotice.actionLabel }}
              </UButton>
              <UButton
                size="xs"
                color="neutral"
                variant="ghost"
                icon="i-lucide-x"
                aria-label="关闭提醒"
                data-testid="urgent-inbox-dismiss"
                @click="dismissNotice"
              />
            </div>
            <!-- 页头：后台页上画下字；工作台页（收银、预约、轮牌）站着用，不放插画，大标题只留给读屏（侧栏和面包屑已经写了是哪页），首屏让给下面的列（设计审查 P2-19）。 -->
            <!-- #title-actions 给 <PageActions> 用：主操作和标题同一行、靠右，有没有说明都一样高；窄屏折到标题下面。工作台页的大标题只给读屏，这里用 ms-auto 把它推到右边。 -->
            <!-- 用 v-show 不用 v-if：切到首页时路由先变、旧页面后卸，v-if 会先拆掉 #title-actions、#page-description，旧页面传送过去的按钮再更新就找不到节点（Vue 报 nextSibling / emitsOptions 为 null）。 -->
            <header
              v-show="showPageHeader"
              :class="route.meta.workbench ? 'mb-0 has-[#title-actions:not(:empty)]:mb-3 has-[#page-description:not(:empty)]:mb-3' : 'mb-5'"
              data-testid="page-header"
            >
              <SpotArt v-if="showPageHeader && route.meta.art && !route.meta.workbench" :name="route.meta.art" class="-ml-1 mb-1 w-[60px]" data-testid="page-art" />
              <div class="flex flex-wrap items-center gap-x-6 gap-y-3">
                <h1 v-if="showPageHeader && route.meta.workbench" class="sr-only">{{ pageTitle }}</h1>
                <div v-else-if="showPageHeader" class="flex min-w-0 flex-1 basis-80 items-center gap-2">
                  <h1 class="text-title font-semibold text-balance">{{ pageTitle }}</h1>
                </div>
                <div id="title-actions" class="flex items-center gap-2 empty:hidden" :class="route.meta.workbench && 'ms-auto'" />
              </div>
              <p id="page-description" class="mt-2 text-muted text-pretty empty:hidden" data-testid="page-description"><span v-if="pageDescription">{{ pageDescription }}</span></p>
            </header>
            <NuxtPage />
          </main>
        </template>
      </UDashboardPanel>

      <LazyGlobalSearch v-if="searchMounted" ref="searchRef" v-model:open="searchOpen" />

      <LazyAiPanel v-if="aiMounted" ref="aiRef" />
    </UDashboardGroup>
  </UApp>
</template>

<style scoped>
.side-item {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 28px;
  padding: 4px 8px;
  border-radius: 6px;
  white-space: nowrap;
  font-size: var(--text-sm);
  cursor: pointer;
}
.side-item:hover {
  background: var(--color-hover);
}
.side-on {
  background: var(--color-selected);
  color: var(--color-ink);
  font-weight: 500;
}
.side-icon {
  width: 18px;
  height: 18px;
  flex: none;
  color: var(--ui-text-muted);
}
.side-on .side-icon {
  color: var(--ui-text);
}
@media (pointer: coarse) {
  .side-item {
    min-height: 44px;
  }
}
</style>
