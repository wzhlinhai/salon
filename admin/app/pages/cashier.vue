<script setup lang="ts">
import type { components } from '~/utils/api'

// 收银：一页一天。今天的左边是找顾客、进行中和已结账，右边是今日收款、未日结、售后和未关联团购券，选中一张单时右边换成收款；
// 过去的日子左边是当天的单，右边对账、日结。日结、单据、售后几页都并在这里。
definePageMeta({ permission: CASHIER_PERMISSIONS, title: '收银' })

type Order = components['schemas']['Order']
const route = useRoute()
const router = useRouter()
const { can } = useMe()
const { businessDate: today, value: setting, error, load } = useStoreToday()
const root = useTemplateRef<HTMLElement>('root')
const counter = useTemplateRef('counter')
const close = useTemplateRef('close')
useHashSection(root)

const canOrder = can('order.create')
const canClose = can('closing.daily')
const canAftersale = can('aftersales.manage')
const windowDays = computed(() => Number(setting('aftersale_window_days')))

// 从别处带着开单、选单的请求进来时，看的一定是今天。
const day = computed({
  get: () => {
    const asked = String(route.query.date ?? '')
    return !route.query.open && !route.query.order && isDay(asked) && asked < today.value ? asked : today.value
  },
  set: value => void router.push({ query: value === today.value ? {} : { date: value } })
})
const isToday = computed(() => day.value === today.value)
// 柜台打开过就留着，去看昨天的账再回来，填了一半的收款还在。
const counterSeen = ref(!!today.value && isToday.value && !route.query.view)
watch(isToday, (value) => {
  if (value && today.value) counterSeen.value = true
})
const busy = computed(() => !!counter.value?.busy || !!close.value?.busy)

// 任何一块改了账，其余几块跟着重读。
const tick = ref(0)
const moved = () => tick.value++
onDataChanged(['orders', 'closing'], moved)

// —— 新开售后 ——
const roster = useCustomerRoster()
const createOpen = ref(false)
const createOrderID = ref('')
const openedAftersale = ref('')

function newAftersale(orderID: string) {
  createOrderID.value = orderID
  createOpen.value = true
}

function onCreated(row: components['schemas']['Aftersale']) {
  openedAftersale.value = row.id
  moved()
}

// 旧网址带来的：?aftersale=<原单> 开售后，?view=close 去最早一个没日结的日子。
async function fromQuery() {
  if (typeof route.query.aftersale === 'string') {
    const orderID = route.query.aftersale
    await router.replace({ query: { ...route.query, aftersale: undefined } })
    if (canAftersale && canOrder) newAftersale(orderID)
  } else if (route.query.view === 'close') {
    const pending = route.query.date || !canClose ? undefined : (await fetchPendingDays(useApi(), today.value)).data?.[0]
    await router.replace({ query: { date: route.query.date ?? pending ?? addDays(today.value, -1) } })
  }
}

async function start() {
  if (!await load()) return
  await fromQuery()
  counterSeen.value ||= isToday.value
}

onMounted(start)
watch(() => [route.query.aftersale, route.query.view], () => {
  if (today.value) void fromQuery()
})

// 告诉 AI 在看哪一天、选中了哪张单（见 usePageContext.ts）。
usePageContext(() => isToday.value
  ? { page: '收银台', ...(counter.value?.orderID ? { kind: 'order' as const, id: counter.value.orderID } : {}) }
  : { page: '日结', date: day.value })
</script>

<template>
  <div ref="root">
    <PageActions>
      <UButton v-if="isToday && counter?.working" color="neutral" variant="ghost" :disabled="busy" data-testid="cashier-back" @click="counter.leave()">返回</UButton>
      <CashierDayPicker v-if="today && !counter?.working" v-model="day" :today="today" :disabled="busy" />
      <!-- 还没读到项目和员工时先置灰占着位置，读到了再点亮，不让右上角的按钮跳出来。 -->
      <PrimaryAction v-if="canOrder && (isToday || !today) && (!counter?.ready || counter.canBegin)">
        <!-- 一屏一个主按钮：选着单时主角是「结账」，「开单」退成灰胶囊。 -->
        <UButton :color="counter?.working ? 'neutral' : 'primary'" :variant="counter?.working ? 'ghost' : 'solid'" :disabled="!counter?.ready" title="开单（Alt N）" @click="counter?.begin()">开单</UButton>
      </PrimaryAction>
    </PageActions>

    <LoadError v-if="error && !today" title="收银页加载失败" :hint="error" @retry="start()" />
    <ListSkeleton v-else-if="!today" :rows="8" />
    <ErrorGroup v-else>
      <CashierCounter
        v-if="canOrder && counterSeen"
        v-show="isToday"
        ref="counter"
        :today="today"
        :backfill-max-days="Number(setting('backfill_max_days'))"
        :window-days="windowDays"
        :active="isToday"
        :refresh-key="tick"
        @moved="moved"
        @aftersale="(order: Order) => newAftersale(order.id)"
      >
        <template #side>
          <CashierMoney v-if="canClose" :today="today" :refresh-key="tick" />
          <CashierPending v-if="canClose" :today="today" :day="today" :refresh-key="tick" @go="day = $event" />
          <CashierAftersales v-if="canAftersale" v-model:opened="openedAftersale" :today="today" :refresh-key="tick" :settings="setting" @decided="moved" />
        </template>
      </CashierCounter>
      <!-- 不开单的人（只对账、只审批）看今天，只有右边那几块。 -->
      <div v-else-if="!canOrder && isToday" class="max-w-140 space-y-12">
        <CashierMoney v-if="canClose" :today="today" :refresh-key="tick" />
        <CashierPending v-if="canClose" :today="today" :day="today" :refresh-key="tick" @go="day = $event" />
        <CashierAftersales v-if="canAftersale" v-model:opened="openedAftersale" :today="today" :refresh-key="tick" :settings="setting" @decided="moved" />
      </div>

      <div v-if="!isToday" :key="day" class="items-start" :class="canOrder && canClose ? 'home-two' : 'max-w-160'">
        <CashierOrders v-if="canOrder" :day="day" :today="today" :refresh-key="tick" :window-days="windowDays" @voided="moved" @changed="moved" @aftersale="order => newAftersale(order.id)" />
        <div v-if="canClose" class="space-y-12">
          <CashierClose ref="close" :day="day" :today="today" :refresh-key="tick" @go="day = $event" @saved="moved" />
          <CashierPending :today="today" :day="day" :refresh-key="tick" @go="day = $event" />
        </div>
      </div>
    </ErrorGroup>

    <AftersaleCreateModal
      v-if="today && canAftersale && canOrder"
      v-model:open="createOpen"
      :business-date="today"
      :window-days="windowDays"
      :initial-order-id="createOrderID"
      :customer-name="(id: string) => roster.label(id, '顾客')"
      :resolve-names="(ids: string[]) => roster.resolve(ids)"
      @created="onCreated"
    />
  </div>
</template>
