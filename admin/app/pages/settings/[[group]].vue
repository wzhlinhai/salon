<script setup lang="ts">
import { matchSettings, placeOf, sectionLabel, visibleSections } from '~/utils/settingsPages'

definePageMeta({ title: '设置', canvas: true })

// 左边一列目录（顶上能搜），右边一次一页。规则页人人看得到，改要有门店设置权限，以后端检查为准。
const toast = useToast()
const route = useRoute()
const { can } = useMe()
const { businessDate: today, settings, error: todayError, load: loadToday } = useStoreToday()
const settingsGuard = useRequestGuard()
const loadError = ref('')
const loaded = ref(settings.value.length > 0)

async function load() {
  const request = settingsGuard.next()
  const data = await loadToday()
  if (!request()) return
  // 读失败时留着上次读到的设置；一次都没读到过才原地给「重试」。
  if (!data) {
    if (settings.value.length) toast.add({ title: todayError.value, color: 'error' })
    else loadError.value = todayError.value
    return
  }
  loadError.value = ''
  loaded.value = true
}

onMounted(load)

const groups = computed(() => visibleSections(can))
const section = computed(() => {
  const wanted = route.params.group
  return typeof wanted === 'string' && wanted ? wanted : 'store'
})
// 地址写错，或者那一页没有权限看：没有的回第一页，没权限的说清楚。
watch(section, (key) => {
  if (groups.value.some(g => g.items.some(s => s.key === key))) return
  void navigateTo(sectionLabel(key) ? '/forbidden' : '/settings', { replace: true })
}, { immediate: true })

// 搜索：按名字和说明找规则；有输入时右边换成结果，原地就能改，清空回到刚才那一页。
const term = ref('')
const searching = computed(() => !!term.value.trim())
const hits = computed(() => matchSettings(settings.value, term.value))
const opened = ref('')

// 全局搜索跳过来时带着 ?item=设置项：滚到那一行，底色亮一下。
const flash = ref('')
let flashTimer: ReturnType<typeof setTimeout> | undefined
watch([() => route.query.item, loaded], async ([item]) => {
  if (!loaded.value || typeof item !== 'string' || !item) return
  term.value = ''
  flash.value = item
  await nextTick()
  document.querySelector(`[data-setting="${CSS.escape(item)}"]`)?.scrollIntoView({ block: 'center' })
  clearTimeout(flashTimer)
  flashTimer = setTimeout(() => {
    flash.value = ''
  }, 2000)
}, { immediate: true })
onBeforeUnmount(() => clearTimeout(flashTimer))

// 一行一条规则的页限宽，名称和右边的值、开关离得近；价目、角色、记录这些多列的表铺满。
const WIDE = ['items', 'card-types', 'groupbuy-deals', 'roles', 'changes', 'cashier', 'ai-results']
const narrow = computed(() => searching.value || !WIDE.includes(section.value))

provideSettingsPage({ settings, today, editable: computed(() => can('settings.manage')), flash, reload: load })
</script>

<template>
  <div class="w-full">
    <div class="grid gap-x-8 px-(--gutter) pt-4 pb-16 sm:pt-6 md:grid-cols-[168px_minmax(0,1fr)]">
      <aside class="self-start md:sticky md:top-6">
        <h1 class="sr-only m-0!">设置</h1>
        <UInput v-model="term" icon="i-lucide-search" placeholder="搜索设置" aria-label="搜索设置" class="w-full" data-testid="settings-search" />
        <nav aria-label="设置目录" class="mt-5 space-y-5" data-testid="settings-sections">
          <div v-for="g in groups" :key="g.label">
            <p class="text-meta text-dimmed">{{ g.label }}</p>
            <NuxtLink
              v-for="s in g.items"
              :key="s.key"
              :to="`/settings/${s.key}`"
              class="-mx-3 flex min-h-8 items-center rounded-md px-3 text-base"
              :class="!searching && section === s.key ? 'bg-fill font-medium' : 'text-muted hover:text-default'"
              :aria-current="!searching && section === s.key ? 'page' : undefined"
              :data-testid="`settings-section-${s.key}`"
              @click="term = ''"
            >{{ s.label }}</NuxtLink>
          </div>
        </nav>
      </aside>

      <div class="min-w-0 md:ps-10">
        <div :class="narrow && 'max-w-192'">
          <LoadError v-if="loadError && !settings.length" title="设置加载失败" :hint="loadError" @retry="load()" />
          <section v-else-if="searching" data-testid="settings-results">
            <SettingsHead :title="hits.length ? `找到 ${hits.length} 项` : '搜索结果'" />
            <EmptyState v-if="!hits.length" :title="`未找到与「${term.trim()}」相关的设置`" />
            <BoxSection v-else rows><SettingRow v-for="s in hits" :key="s.key" :setting="s" :place="sectionLabel(placeOf(s).section)" :open="opened === s.key" @toggle="opened = opened === s.key ? '' : s.key" /></BoxSection>
          </section>
          <template v-else>
            <SettingsStore v-if="section === 'store'" />
            <SettingsBooking v-else-if="section === 'booking'" />
            <SettingsRotation v-else-if="section === 'rotation'" />
            <SettingsCashier v-else-if="section === 'cashier'" />
            <SettingsItems v-else-if="section === 'items'" />
            <SettingsCards v-else-if="section === 'card-types'" />
            <SettingsDeals v-else-if="section === 'groupbuy-deals'" />
            <SettingsStaffing v-else-if="section === 'options'" />
            <SettingsShifts v-else-if="section === 'shifts'" />
            <SettingsCommission v-else-if="section === 'commission'" />
            <SettingsRoles v-else-if="section === 'roles'" />
            <SettingsAi v-else-if="section === 'ai'" />
            <SettingsMemory v-else-if="section === 'ai-memory'" />
            <SettingsStoreSkills v-else-if="section === 'ai-skills'" />
            <SettingsAiResults v-else-if="section === 'ai-results'" />
            <SettingsChanges v-else-if="section === 'changes'" />
          </template>
        </div>
      </div>
    </div>
  </div>
</template>
