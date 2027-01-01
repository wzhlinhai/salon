<script setup lang="ts">
import type { components } from '~/utils/api'

// 顾客页「散客单」：没留手机号的人认不出是不是同一位，所以按单列，不按人列。
type Row = components['schemas']['UnidentifiedOrder']

const props = defineProps<{ responsibleId?: string }>()
const emit = defineEmits<{ identified: [] }>()
const PAGE = 50
const api = useApi()
const { can } = useMe()

const items = ref<Row[]>([])
const total = ref(0)
const offset = ref(0)
const loaded = ref(false)
const loadError = ref('')
const listAction = useGuardedAction()
const { busy: loading } = listAction
const identify = useTemplateRef<{ begin: (customerID: string, about?: string) => void }>('identify')

async function load() {
  await listAction.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_unidentified_orders', { body: { responsible_staff_id: props.responsibleId, limit: PAGE, offset: offset.value } })
    if (!current()) return
    if (!data) {
      items.value = []
      total.value = 0
      loadError.value = errorText(error)
      return
    }
    // 补了号的单会离开这里：当前页空了就退回最后一页。
    const last = Math.floor(Math.max(data.total - 1, 0) / PAGE) * PAGE
    if (!data.items.length && offset.value > last) {
      offset.value = last
      void load()
      return
    }
    loadError.value = ''
    items.value = data.items
    total.value = data.total
    loaded.value = true
  })
}

function changePage(change: number) {
  offset.value += change * PAGE
  void load()
}

watch(() => props.responsibleId, () => {
  offset.value = 0
  void load()
})
onMounted(load)

const itemText = (row: Row) => row.items.join('、') || '无项目'
const kindText = (row: Row) => [row.gender === 'male' ? '男客' : '女客', row.groupbuy ? '团购' : ''].filter(Boolean).join('，')

function begin(row: Row) {
  identify.value?.begin(row.customer_id, `${dayLabel(row.business_date)}，${itemText(row)}，${yuan(row.amount)}`)
}

function onIdentified() {
  void load()
  emit('identified')
}
</script>

<template>
  <div>
    <LoadError v-if="loadError && !loading" class="p-5" title="散客单加载失败" :hint="loadError" @retry="load()" />
    <EmptyState v-else-if="loaded && !items.length && !loading" title="暂无散客单" class="px-5 py-4" />
    <ListSkeleton v-else-if="!items.length" class="px-2" />
    <div v-else class="overflow-x-auto" data-testid="unidentified-orders" :aria-busy="loading">
      <table class="roster">
        <thead>
          <tr><th>到店</th><th>项目</th><th>做的人</th><th class="text-right">实收</th><th v-if="can('customer.edit')"><span class="sr-only">操作</span></th></tr>
        </thead>
        <tbody>
          <tr v-for="row in items" :key="row.order_id" data-testid="unidentified-order">
            <td class="whitespace-nowrap">{{ dayLabel(row.business_date) }}<p>{{ storeTime(row.opened_at) }}</p></td>
            <td>{{ itemText(row) }}<p>{{ kindText(row) }}</p></td>
            <td><template v-if="row.staff.length">{{ row.staff.join('、') }}</template><span v-else class="text-dimmed">—</span></td>
            <td class="text-right whitespace-nowrap">{{ yuanFixed(row.amount) }}</td>
            <td v-if="can('customer.edit')" class="text-right whitespace-nowrap"><UButton size="sm" color="neutral" variant="ghost" :aria-label="`补手机号：${dayLabel(row.business_date)} ${itemText(row)}`" @click="begin(row)">补手机号</UButton></td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="total > PAGE" class="pager flex items-center justify-end gap-2 text-meta text-dimmed">
      <UButton size="sm" color="neutral" variant="ghost" :disabled="offset === 0 || loading" @click="changePage(-1)">上一页</UButton>
      <span class="tabular-nums">第 {{ offset / PAGE + 1 }} 页，共 {{ Math.ceil(total / PAGE) }} 页</span>
      <UButton size="sm" color="neutral" variant="ghost" :disabled="offset + PAGE >= total || loading" @click="changePage(1)">下一页</UButton>
    </div>
    <IdentifyCustomerModal ref="identify" @identified="onIdentified" />
  </div>
</template>
