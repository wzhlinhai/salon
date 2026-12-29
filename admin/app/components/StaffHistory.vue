<script setup lang="ts">
import type { components } from '~/utils/api'

// 一个人从开始到现在的累计，不跟月份走：左边做过的项目，右边主做过的顾客。
// 用时代表现在的水平：后端按最近 30 单取中位数，满 20 单才给；只有店长和本人进得来这一页。
type Schema = components['schemas']
const props = defineProps<{ staffId: string, today: string }>()
const api = useApi()
const { can } = useMe()
const history = ref<Schema['StaffHistory'] | null>(null)
const loadError = ref('')
const action = useGuardedAction()
const kept = useKept('staff-history', { history }, () => [props.staffId])
// 这一块在员工页最上面，先各列 4 条，让这个月的工资和业绩也留在第一屏边上。
const SHORT = 4
const all = ref(false)
const allPeople = ref(false)

async function load() {
  loadError.value = ''
  await action.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/get_staff_history', { body: { staff_id: props.staffId } })
    if (!current()) return
    if (data) {
      history.value = data
      kept.save()
      return
    }
    kept.drop()
    loadError.value = errorText(error)
  })
}

onMounted(load)
watch(() => props.staffId, () => {
  history.value = null
  all.value = false
  allPeople.value = false
  void load()
})
onDataChanged(['orders', 'customers'], load)

const items = computed(() => history.value?.items ?? [])
const shown = computed(() => all.value ? items.value : items.value.slice(0, SHORT))
const timed = computed(() => items.value.some(item => item.timing.minutes !== null))

const regulars = computed(() => allPeople.value ? history.value?.regulars ?? [] : history.value?.regulars.slice(0, SHORT) ?? [])
// 新来的人两边都是空的，整块不出现。
const nothing = computed(() => !!history.value && !items.value.length && !history.value.customers.served)

const people = computed(() => {
  const c = history.value?.customers
  if (!c) return []
  return [
    { label: '服务过', value: c.served },
    { label: '指定过', value: c.designated },
    { label: '来过两次以上', value: c.repeat }
  ]
})
const dayText = (date: string) => date === props.today ? '今天' : date.slice(0, 4) === props.today.slice(0, 4) ? shortDate(date) : `${date.slice(0, 4)}年${shortDate(date)}`

function open(customer: Schema['StaffRegular'], event: MouseEvent) {
  const el = (event.currentTarget as HTMLElement).querySelector<HTMLElement>('[data-name]')
  if (el) handOffName(customer.customer_id, customer.name ?? '未填姓名', '', el)
}
</script>

<template>
  <LoadError v-if="loadError && !history" title="项目和顾客记录加载失败" :hint="loadError" @retry="load()" />
  <div v-else-if="!nothing" class="home-two items-start" data-testid="staff-history">
    <section class="ruled min-w-0" data-testid="staff-items">
      <h2 class="text-lead font-semibold">做过的项目</h2>
      <FigureSkeleton v-if="!history" />
      <EmptyState v-else-if="!items.length" title="还没有做过项目" />
      <template v-else>
        <p class="mt-1 text-meta text-dimmed">{{ timed ? '用时从开单到结账，取最近 30 单的中间值' : '每个项目满 20 单后显示用时，只算单独做这一项的单' }}</p>
        <ul class="mt-2">
          <li v-for="item in shown" :key="item.item_id" class="flex items-baseline justify-between gap-6 border-b border-line last:border-0 py-2.5 text-base">
            <span class="min-w-0">
              <span class="block truncate font-medium">{{ item.item_name }}</span>
              <span class="block text-meta text-dimmed tabular-nums">{{ staffItemTimes(item) }}</span>
            </span>
            <span v-if="timed" class="shrink-0 text-right tabular-nums">
              <template v-if="item.timing.minutes !== null">
                <span class="block">{{ item.timing.minutes }} 分钟</span>
                <span class="block text-meta text-dimmed">{{ staffItemPace(item.timing) }}</span>
              </template>
              <span v-else class="block text-meta text-dimmed">记录不足</span>
            </span>
          </li>
        </ul>
        <button v-if="!all && items.length > SHORT" type="button" class="unfold mt-2" @click="all = true">展开全部</button>
      </template>
    </section>

    <section class="ruled min-w-0" data-testid="staff-customers">
      <h2 class="text-lead font-semibold">服务过的顾客</h2>
      <FigureSkeleton v-if="!history" />
      <EmptyState v-else-if="!history.customers.served" title="还没有主做过留了手机号的顾客" />
      <template v-else>
        <p class="mt-1 text-meta text-dimmed">主做过、留了手机号的顾客</p>
        <dl class="mt-3 flex flex-wrap gap-x-10 gap-y-3 tabular-nums">
          <div v-for="fact in people" :key="fact.label"><dt class="text-meta text-dimmed">{{ fact.label }}</dt><dd class="text-lead font-medium">{{ fact.value }} 位</dd></div>
        </dl>
        <ul v-if="can('customer.view') && regulars.length" class="mt-4" aria-label="常找这位员工的顾客">
          <li v-for="customer in regulars" :key="customer.customer_id">
            <NuxtLink :to="`/customers/${customer.customer_id}`" class="-mx-3 flex items-baseline justify-between gap-6 rounded-md px-3 py-2.5 text-base hover:bg-fill" @click="open(customer, $event)">
              <span data-name class="min-w-0 truncate font-medium">{{ customer.name ?? '未填姓名' }}</span>
              <span class="shrink-0 text-meta text-dimmed tabular-nums">来过 {{ customer.visits }} 次，最近{{ dayText(customer.last_visit) }}</span>
            </NuxtLink>
          </li>
        </ul>
        <button v-if="can('customer.view') && !allPeople && history.regulars.length > SHORT" type="button" class="unfold mt-2" @click="allPeople = true">展开全部</button>
      </template>
    </section>
  </div>
</template>
