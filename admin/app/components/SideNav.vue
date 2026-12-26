<script setup lang="ts">
// 左侧栏（DESIGN.md「外壳」）：每天用的几页常驻，其余收进「更多」，在原位展开；1150 以下只留图标。
const props = defineProps<{ items: NavItem[], count: number }>()

const route = useRoute()
const storeName = useState('store-name', () => '')

// 收起时只留当前那一页，免得侧栏上看不出自己在哪。记住上次是展开还是收起。
const open = ref(localStorage.getItem('nav-more') === '1')
watch(open, value => localStorage.setItem('nav-more', value ? '1' : '0'))
const main = computed(() => props.items.filter(item => MAIN_NAV.includes(item.to)))
const rest = computed(() => [
  ...props.items.filter(item => !MAIN_NAV.includes(item.to) && item.area !== '规则'),
  ...(props.items.some(item => item.area === '规则') ? [{ label: '门店规则', icon: AREA_ICONS['规则'], to: RULES_PATH }] : [])
])
const foldable = computed(() => rest.value.length > 1)
const extra = computed(() => open.value || !foldable.value ? rest.value : rest.value.filter(item => current(item.to)))

function current(to: string) {
  return to === RULES_PATH ? navAreaOf(route.path) === '规则' : onNavItem(to, route.path)
}

const ROW = 'flex h-9 shrink-0 items-center gap-3 rounded-md px-3 text-sm whitespace-nowrap max-[1150px]:h-10 max-[1150px]:justify-center max-[1150px]:px-0 pointer-coarse:h-11'
const LABEL = 'max-[1150px]:sr-only'
const rowClass = (on: boolean) => [ROW, on ? 'bg-page font-medium text-highlighted shadow-picked' : 'text-toned hover:bg-fill-hover hover:text-default']
</script>

<template>
  <aside class="flex w-(--side) shrink-0 flex-col bg-side px-3 pt-6 pb-4">
    <p class="mb-4 min-h-6 truncate px-3 text-lead font-semibold max-[1150px]:hidden" :title="storeName">{{ storeName }}</p>
    <nav class="-mx-1 flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto px-1 pb-2" aria-label="主导航" data-testid="side-nav">
      <template v-for="item in main" :key="item.to">
        <NuxtLink :to="item.to" :title="item.label" :class="rowClass(current(item.to))" :aria-current="current(item.to) ? 'page' : undefined">
          <UIcon :name="item.icon" class="size-4.5 shrink-0" aria-hidden="true" /><span data-nav-label :class="LABEL">{{ item.label }}</span>
        </NuxtLink>
        <NuxtLink v-if="item.to === '/'" to="/inbox" title="待处理" data-testid="inbox-nav" class="relative" :class="rowClass(route.path === '/inbox')" :aria-current="route.path === '/inbox' ? 'page' : undefined">
          <UIcon :name="INBOX_ICON" class="size-4.5 shrink-0" aria-hidden="true" /><span :class="LABEL">待处理</span>
          <span v-if="count" data-testid="inbox-count" class="ms-auto text-meta font-medium text-default tabular-nums max-[1150px]:absolute max-[1150px]:top-0.5 max-[1150px]:right-1 max-[1150px]:text-xs">{{ count }}<span class="sr-only"> 件待处理</span></span>
        </NuxtLink>
      </template>
      <NuxtLink v-for="item in extra" :key="item.to" :to="item.to" :title="item.label" :class="rowClass(current(item.to))" :aria-current="current(item.to) ? 'page' : undefined">
        <UIcon :name="item.icon" class="size-4.5 shrink-0" aria-hidden="true" /><span data-nav-label :class="LABEL">{{ item.label }}</span>
      </NuxtLink>
      <button v-if="foldable" type="button" class="text-meta font-semibold text-dimmed transition-colors hover:text-highlighted" :class="ROW" :title="open ? '收起' : '更多'" :aria-expanded="open" data-testid="nav-more" @click="open = !open">
        <UIcon :name="open ? 'i-lucide-chevron-up' : 'i-lucide-chevron-down'" class="size-4.5 shrink-0" aria-hidden="true" /><span :class="LABEL">{{ open ? '收起' : '更多' }}</span>
      </button>
    </nav>
    <PersonalMenu docked />
  </aside>
</template>
