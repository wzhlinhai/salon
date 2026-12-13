<script setup lang="ts">
import type { CouponOrderOption } from '~/utils/cashier'

// 选完仍显示同样的线索，点「关联」前无需重新打开下拉核对。
const NONE = '__none__'
const props = defineProps<{ options: CouponOrderOption[] }>()
const orderID = defineModel<string>({ required: true })
const toast = useToast()
const items = computed(() => [{ label: '选择挂单', value: NONE, detail: [] }, ...props.options])
const selected = computed(() => items.value.find(item => item.value === orderID.value))

// 同事结账或并单后，这个 ID 不再能选。不能把旧 ID 当成一行文字，更不能替前台换成下一张。
watch(selected, (item) => {
  if (item) return
  orderID.value = NONE
  toast.add({ title: '原挂单已不在进行中，请重新选择', color: 'warning' })
})
</script>

<template>
  <USelect
    v-model="orderID"
    :items="items"
    class="w-full"
    :ui="{ value: 'whitespace-normal wrap-anywhere text-left', itemLabel: 'whitespace-normal wrap-anywhere' }"
  >
    <template #default>
      {{ selected?.label }}
      <span v-if="selected?.detail.length" class="flex flex-wrap gap-x-2 text-meta text-muted tabular-nums">
        <span v-for="part in selected.detail" :key="part">{{ part }}</span>
      </span>
    </template>
    <template #item-label="{ item }">
      {{ item.label }}
      <span v-if="item.detail.length" class="flex flex-wrap gap-x-2 text-meta text-muted tabular-nums">
        <span v-for="part in item.detail" :key="part">{{ part }}</span>
      </span>
    </template>
  </USelect>
</template>
