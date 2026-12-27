<script setup lang="ts">
import type { components } from '~/utils/api'
import { matchSettings, placeOf, sectionLabel } from '~/utils/settingsPages'

type Overview = components['schemas']['CustomerOverview']
type Staff = components['schemas']['Staff']
interface SearchItem {
  label: string
  description?: string
  icon?: string
  slot?: string
  hint?: string
  ui?: { itemLeadingIcon: string }
  onSelect?: (event: Event) => void
}

// 全局搜索：输一个字同时找顾客、员工、设置、页面；搜到顾客时把「直接做」紧跟在顾客后面，不必滚到最底。
// 顾客那行先写「上次做了什么」，不写编号；搜到的顾客可以直接开单、约时间：只有一位时动作写着名字，几位时先列出来点名，退回来还是刚才的词和结果；搜不到的手机号，最后一行就是「用这个号新建」。
// 设置项按名字和说明找，选中跳到对应的组和行。页面来自用户看得到的导航；顾客、员工、各个动作都只在有对应权限时出现。
const open = defineModel<boolean>('open', { required: true })

const api = useApi()
const toast = useToast()
const { me, can } = useMe()
const { ask: askAi } = useAiChat()
const term = ref('')
const customers = ref<Overview[]>([])
// 顾客结果是按哪个词查出来的：词换了、新结果没到之前，不算「搜不到」。
const searchedFor = ref('')
const searching = ref(false)
const staff = ref<Staff[]>([])
// 设置项：每次打开取一遍（get_settings 人人可看），按名字和说明在本机找，选中跳到那一组、那一行。
const storeSettings = useStoreToday()
const guard = useRequestGuard()
let timer: ReturnType<typeof setTimeout> | undefined

// 点名（「选一位顾客开单」点进去）时输入框改绑 pickTerm，只筛点名列表；term 和搜到的顾客原样留着，退回来不用重输。
// 不用 Nuxt UI 的子菜单：它进出都清空搜索词，组件外接不住。
interface Picking { label: string, placeholder: string, items: SearchItem[] }
const picking = ref<Picking | null>(null)
const pickTerm = ref('')
const inputTerm = computed({
  get: () => picking.value ? pickTerm.value : term.value,
  set: (value: string) => {
    if (picking.value) pickTerm.value = value
    else term.value = value
  }
})

function stopPicking() {
  picking.value = null
  pickTerm.value = ''
}

// 点名框空着按退格就退回，和组件自带的子菜单一样。
function onKeydown(event: KeyboardEvent) {
  if (!open.value || !picking.value || pickTerm.value || event.key !== 'Backspace') return
  const input = event.target
  if (!(input instanceof HTMLInputElement) || !input.closest('[role="dialog"]')) return
  event.preventDefault()
  stopPicking()
}

onMounted(() => document.addEventListener('keydown', onKeydown, true))
onBeforeUnmount(() => document.removeEventListener('keydown', onKeydown, true))

const said = computed(() => term.value.trim())
const phoneDigits = computed(() => said.value.replace(/[\s-]/g, ''))
const looksLikePhone = computed(() => /^1\d{10}$/.test(phoneDigits.value))

async function searchCustomers(query: string) {
  const current = guard.next()
  searching.value = true
  const { data } = await api.POST('/api/ops/list_customer_overview', { body: { query, limit: 5 } })
  if (!current()) return
  searching.value = false
  // 没查成（断网、出错）不算「搜不到」：不出「用这个号新建」，说一声。
  if (!data) {
    toast.add({ title: '顾客查询失败', description: '请检查网络后重试', color: 'error' })
    return
  }
  customers.value = data.items
  searchedFor.value = query
}

watch(term, () => {
  clearTimeout(timer)
  // 换了词就清掉上一词的顾客结果，免得快速回车选中旧结果。
  guard.invalidate()
  customers.value = []
  searchedFor.value = ''
  searching.value = false
  if (!can('customer.view') || !said.value) return
  searching.value = true
  // 手机号按数字查：粘贴进来的「138 1234 5678」也能找到人。
  const query = looksLikePhone.value ? phoneDigits.value : said.value
  timer = setTimeout(() => searchCustomers(query), 300)
})

// 员工不多，每次打开搜索取一遍（刚入职、刚停用的人也对得上），按名字在本机找。
// 没读出来就说一声，手上已有的名单先留着用。
watch(open, async (value) => {
  if (!value || !can('staff.manage')) return
  const { data } = await api.POST('/api/ops/list_staff', { body: {} })
  if (!open.value) return
  if (!data) {
    toast.add({ title: '员工加载失败', description: '仍可搜索顾客和页面，重新打开后再次加载', color: 'warning' })
    return
  }
  staff.value = data.staff
})

watch(open, (value) => {
  if (value) void storeSettings.load()
  else stopPicking()
})

// 换人登录时清掉上一个人的搜索词、结果和员工名单。
watch(() => me.value?.staff.id, () => {
  clearTimeout(timer)
  guard.invalidate()
  stopPicking()
  term.value = ''
  customers.value = []
  searchedFor.value = ''
  staff.value = []
  open.value = false
})

onBeforeUnmount(() => clearTimeout(timer))

function go(to: Parameters<typeof navigateTo>[0]) {
  stopPicking()
  open.value = false
  term.value = ''
  void navigateTo(to)
}

const helpOpen = useHelpOpen()

function showHelp() {
  open.value = false
  term.value = ''
  helpOpen.value = true
}

function customerLine(row: Overview) {
  return [row.customer.phone, settledOrderCount(row), lastOrderMeta(row)].filter(Boolean).join('，')
}

const customerName = (row: Overview) => row.customer.name || UNNAMED_CUSTOMER

// 新建顾客：手机号从搜索框带过去。
const createOpen = ref(false)
const createPhone = ref('')

// 「直接做」：只搜到一位时动作直接写名字（「给王姐开单」）；搜到几位时不替人挑，
// 动作写「选一位顾客开单」，回车在同一个框里列出搜到的人（带手机号、上次做了什么）再点名。
// 不让动作跟着高亮或 Tab 换人：高亮停在一位、动作写着另一位，同名或没填姓名时分不清给谁开。
function customerAction(verb: string, icon: string, to: (row: Overview) => Parameters<typeof navigateTo>[0]): SearchItem {
  const [only] = customers.value
  if (only && customers.value.length === 1) return { label: `给${customerName(only)}${verb}`, icon, onSelect: () => go(to(only)) }
  const label = `选择顾客${verb}`
  const items = customers.value.map(row => ({
    label: customerName(row),
    description: customerLine(row),
    slot: 'person',
    hint: verb,
    onSelect: () => go(to(row))
  }))
  return {
    label,
    icon,
    onSelect: (event) => {
      // 拦下选中：不然搜索框当成选完了，会关掉。
      event.preventDefault()
      picking.value = { label, placeholder: `选择顾客${verb}`, items }
    }
  }
}

// 并进大页里的旧页面（日结、工资表、项目与价格……）输原来的名字也能到。
const visiblePages = computed(() => navItems
  .filter(item => !item.permission || can(item.permission))
  .flatMap(item => [item, ...(item.also ?? []).filter(old => !old.permission || can(old.permission)).map(old => ({ ...old, icon: item.icon }))]))

type Group = { id: string, label?: string, ignoreFilter?: boolean, items: SearchItem[] }

const groups = computed<Group[]>(() => picking.value ? pickGroups(picking.value) : searchGroups())

// 点名时只列搜到的人（按名字、手机号筛），最底下一行退回。
function pickGroups(pick: Picking): Group[] {
  return [
    { id: 'pick', label: pick.label, items: pick.items },
    {
      id: 'pick-back',
      ignoreFilter: true,
      items: [{
        label: '返回搜索结果',
        icon: 'i-lucide-arrow-left',
        ui: { itemLeadingIcon: 'text-muted' },
        onSelect: (event) => {
          event.preventDefault()
          stopPicking()
        }
      }]
    }
  ]
}

function searchGroups(): Group[] {
  const list: Group[] = []
  const pages = {
    id: 'pages',
    label: '页面',
    items: visiblePages.value.map(item => ({
      label: item.label,
      icon: item.icon,
      ui: { itemLeadingIcon: 'text-muted' },
      onSelect: () => go(item.to)
    }))
  }
  pages.items.push({ label: '使用说明与快捷键', icon: 'i-lucide-help-circle', ui: { itemLeadingIcon: 'text-muted' }, onSelect: showHelp })
  // 输入正好是一个页面名（「收银」）时页面排最前，回车就去那页，不被名字里带这两个字的顾客抢走。
  const pageFirst = visiblePages.value.some(item => item.label === said.value)
  if (pageFirst) list.push(pages)
  if (said.value && customers.value.length) {
    list.push({
      id: 'customers',
      label: '顾客',
      // 后端已按手机号、后四位和姓名查好，不再让组件按标签二次过滤。
      ignoreFilter: true,
      items: customers.value.map(row => ({
        label: customerName(row),
        description: customerLine(row),
        slot: 'person',
        hint: '查看档案',
        onSelect: () => go(`/customers/${row.customer.id}`)
      }))
    })
    const quickActions: SearchItem[] = []
    if (can('order.create')) quickActions.push(customerAction('开单', 'i-lucide-receipt-text', row => ({ path: '/cashier', query: { open: 'customer', customer: row.customer.id } })))
    if (can('booking.manage')) quickActions.push(customerAction('新建预约', 'i-lucide-clock', row => ({ path: '/bookings', query: { book: row.customer.id } })))
    if (quickActions.length) list.push({ id: 'actions', label: '快捷操作', ignoreFilter: true, items: quickActions })
  }
  const people = said.value ? staff.value.filter(person => person.name.includes(said.value) || person.aliases.some(a => a.includes(said.value))).slice(0, 5) : []
  if (people.length) {
    list.push({
      id: 'staff',
      label: '员工',
      ignoreFilter: true,
      items: people.map(person => ({
        label: person.name,
        description: [person.position?.name, person.active ? '' : '已停用'].filter(Boolean).join('，') || undefined,
        slot: 'person',
        hint: '打开详情',
        onSelect: () => go(`/staff/${person.id}`)
      }))
    })
  }
  const settingHits = matchSettings(storeSettings.settings.value, said.value).slice(0, 5)
  if (settingHits.length) {
    list.push({
      id: 'settings',
      label: '设置',
      ignoreFilter: true,
      items: settingHits.map(s => ({
        label: s.label,
        description: sectionLabel(placeOf(s).section) || undefined,
        icon: 'i-lucide-settings',
        ui: { itemLeadingIcon: 'text-muted' },
        onSelect: () => go({ path: `/settings/${placeOf(s).section}`, query: { item: s.key } })
      }))
    })
  }
  if (!pageFirst) list.push(pages)
  const nobody = searchedFor.value === phoneDigits.value && !searching.value && !customers.value.length
  if (looksLikePhone.value && nobody && can('customer.edit')) {
    const phone = phoneDigits.value.replace(/^(\d{3})(\d{4})(\d{4})$/, '$1 $2 $3')
    list.push({
      id: 'actions',
      label: '快捷操作',
      ignoreFilter: true,
      items: [{
        label: `用 ${phone} 新建顾客`,
        icon: 'i-lucide-user-plus',
        onSelect: () => {
          createPhone.value = phone
          open.value = false
          term.value = ''
          createOpen.value = true
        }
      }]
    })
  }
  return list
}

// 命令列表会自动选中第一项，查顾客还没回来时也一样。问 AI 放到列表外，只有主动按下按钮才发送。
function askFromSearch() {
  const words = said.value
  if (!open.value || picking.value || !words) return
  open.value = false
  term.value = ''
  askAi(words)
}

// 列表变空时，组件可能还让读屏指向已移除的上一项；有结果时仍由组件跟着方向键更新。
const searchId = useId()

function clearRemovedOption() {
  const input = document.getElementById(searchId)
  const active = input?.getAttribute('aria-activedescendant')
  if (active && !document.getElementById(active)) input?.removeAttribute('aria-activedescendant')
}

const emptyTitle = computed(() => {
  if (!picking.value && said.value && can('customer.view')) {
    if (searching.value) return '顾客查询中…'
    if (!searchedFor.value) return '顾客查询失败，请检查网络后重试'
  }
  return '无匹配结果'
})
</script>

<template>
  <UDashboardSearch
    v-model:open="open"
    v-model:search-term="inputTerm"
    :groups="groups"
    :input="{ id: searchId }"
    :color-mode="false"
    :transition="false"
    :search-delay="0"
    :loading="searching && !picking"
    title="搜索"
    :placeholder="picking?.placeholder ?? '搜索顾客、员工、设置、页面，或向 AI 发送指令'"
    :ui="{ input: '[&>input]:pe-20 [&>input]:text-ellipsis', modal: 'bg-fill sm:h-auto sm:max-h-[min(70dvh,520px)] sm:max-w-140', item: 'min-h-8 items-center px-3 before:rounded-md data-highlighted:not-data-disabled:before:bg-page data-highlighted:not-data-disabled:before:shadow-picked', itemLeadingIcon: 'size-4.5', label: 'text-meta font-normal text-muted', viewport: 'divide-y-0 pb-2', itemDescription: 'text-meta', footer: 'shrink-0', empty: 'px-3 py-1' }"
  >
    <template #empty>
      <EmptyState :title="emptyTitle" role="status" @vue:mounted="clearRemovedOption" />
    </template>
    <template v-if="said && !picking" #footer>
      <button type="button" class="flex w-full min-w-0 items-center gap-2 rounded-md px-2 py-2 text-start text-sm hover:bg-hover" @click="askFromSearch">
        <UIcon name="i-lucide-message-circle" class="size-4 shrink-0 text-muted" aria-hidden="true" />
        <span class="truncate" :title="said">问 AI：{{ said }}</span>
      </button>
    </template>
    <template #close>
      <button type="button" class="shrink-0 rounded-md px-2 py-1 text-meta text-dimmed hover:text-muted" @click="open = false"><span class="hidden sm:inline">Esc </span>关闭</button>
    </template>
    <template #person-leading>
      <UIcon name="i-lucide-user-round" class="size-5 shrink-0 text-dimmed" aria-hidden="true" />
    </template>
    <template #person-trailing="{ item }">
      <span class="hidden text-meta text-muted group-data-highlighted:inline">↵ {{ item.hint }}</span>
    </template>
  </UDashboardSearch>
  <NewCustomerModal v-model:open="createOpen" :phone="createPhone" />
</template>
