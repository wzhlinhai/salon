<script setup lang="ts">
import type { CustomerGlance } from '~/composables/useCustomerGlance'

// 顾客小卡片：点名字弹出一张纸，只放上次做了什么、怎么做的、卡里还剩多少；完整的去档案页。
// 打开时才取数，同一张卡片关了再开不重取。触发元素由使用方放进默认插槽（要是按钮）。
const props = defineProps<{ customerId: string }>()

const { load } = useCustomerGlance()
const open = ref(false)
const glance = ref<CustomerGlance | null>(null)
const loading = ref(false)
const failed = ref(false)

async function read() {
  loading.value = true
  failed.value = false
  const id = props.customerId
  const data = await load(id).catch(() => null)
  if (id !== props.customerId) return
  loading.value = false
  glance.value = data
  failed.value = !data
}

// 有没读全的，再打开时重读。
watch(open, (value) => {
  if (value && (glance.value?.customer.id !== props.customerId || glance.value.missing.length)) void read()
})
</script>

<template>
  <UPopover v-model:open="open" :content="{ side: 'right', align: 'start', sideOffset: 8 }">
    <slot />
    <template #content>
      <div class="w-80 p-4 text-sm" data-testid="customer-peek">
        <ListSkeleton v-if="loading" :rows="2" />
        <LoadError v-else-if="failed || !glance" title="顾客资料加载失败" hint="过敏等安全提醒未显示" @retry="read" />
        <template v-else>
          <p class="truncate text-base font-semibold">{{ customerLabel(glance.customer) }}</p>
          <p class="truncate text-meta text-muted tabular-nums">
            {{ [glance.customer.phone, glance.balance ? `储值卡余 ${yuan(money(glance.balance))}` : ''].filter(Boolean).join('，') || '未留手机号' }}
          </p>
          <SafetyNote :labels="glance.customer.active_safety_labels" class="mt-3" />
          <div class="mt-4 space-y-1.5">
            <template v-if="glance.last">
              <p class="text-meta text-dimmed">上次，{{ monthDay(glance.last.date) }}<template v-if="glance.last.staff">，{{ glance.last.staff }}</template></p>
              <p>{{ glance.last.items }}<template v-if="glance.last.result">，{{ glance.last.result }}</template></p>
            </template>
            <p v-else-if="!glance.missing.includes('到店记录')" class="text-muted">新客</p>
            <p v-if="glance.formula" class="text-meta text-muted">配方 {{ glance.formula.formula }}</p>
            <p v-if="glance.customer.preferences" class="said text-muted">{{ glance.customer.preferences }}</p>
            <p v-if="glance.counts" class="text-meta text-muted">次卡剩 <span class="text-default tabular-nums">{{ glance.counts }}</span> 次</p>
          </div>
          <LoadError v-if="glance.missing.length" class="mt-2" :title="`${glance.missing.join('、')}加载失败`" data-testid="glance-partial" @retry="read" />
          <div class="mt-4">
            <UButton :to="`/customers/${glance.customer.id}`" size="sm" color="neutral" variant="ghost" class="bg-page" @click="open = false">查看档案</UButton>
          </div>
        </template>
      </div>
    </template>
  </UPopover>
</template>
