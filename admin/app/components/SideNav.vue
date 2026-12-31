<script setup lang="ts">
// 左侧栏（DESIGN.md「外壳」）：七个入口全部常驻；待处理的数挂在「今天」后面。1150 以下只留图标。
defineProps<{ items: NavItem[], count: number }>()

const route = useRoute()
const storeName = useState('store-name', () => '')
// 店名没读到时先写这台电脑上次记下的，侧栏顶上不空着。
const lastName = localStorage.getItem(STORE_NAME_KEY) ?? ''
watch(storeName, (name) => {
  if (name) localStorage.setItem(STORE_NAME_KEY, name)
}, { immediate: true })

// 几乎每一页都先问营业日和设置，鼠标停上来就先问。
const warmNav = useWarm((_to: string) => warm('/api/ops/get_settings', { body: {} }))

const ROW = 'relative flex h-9 shrink-0 items-center gap-3 rounded-md px-3 text-sm whitespace-nowrap max-[1150px]:h-10 max-[1150px]:justify-center max-[1150px]:px-0 pointer-coarse:h-11'
const rowClass = (on: boolean) => [ROW, on ? 'bg-page font-medium text-highlighted shadow-picked' : 'text-toned hover:bg-fill-hover hover:text-default']
</script>

<template>
  <aside class="flex w-(--side) shrink-0 flex-col bg-side px-3 pt-6 pb-4">
    <div class="mb-4 flex h-8 shrink-0 items-center gap-3 px-3 max-[1150px]:justify-center max-[1150px]:px-0" :title="storeName || lastName">
      <span class="flex w-5 shrink-0 justify-center"><StoreLogo class="size-7 shrink-0 text-highlighted" /></span>
      <p class="min-w-0 truncate text-base leading-8 font-semibold max-[1150px]:hidden" data-testid="store-name">{{ storeName || lastName }}</p>
    </div>
    <nav class="-mx-1 flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto px-1 pb-2" aria-label="主导航" data-testid="side-nav">
      <NuxtLink v-for="item in items" :key="item.to" v-bind="warmNav(item.to)" :to="item.to" :title="item.label" :class="rowClass(onNavItem(item.to, route.path))" :aria-current="onNavItem(item.to, route.path) ? 'page' : undefined">
        <span class="grid w-5 shrink-0 place-items-center" data-nav-icon aria-hidden="true"><UIcon :name="item.icon" class="size-4.5" /></span><span data-nav-label class="max-[1150px]:sr-only">{{ item.label }}</span>
        <span v-if="item.to === '/' && count" data-testid="inbox-count" title="待处理" class="ms-auto text-meta font-medium text-default tabular-nums max-[1150px]:absolute max-[1150px]:top-0.5 max-[1150px]:right-1 max-[1150px]:text-xs">{{ count }}<span class="sr-only"> 件待处理</span></span>
      </NuxtLink>
    </nav>
    <PersonalMenu docked />
  </aside>
</template>
