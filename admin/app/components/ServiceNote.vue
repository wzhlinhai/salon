<script setup lang="ts">
import type { components } from '~/utils/api'

// 顾客档案里的一个做过的项目：名称、配方、效果和反馈，可以就地记录或修改。
// large 用在「上次到店」，历史到店用小号。
type HistoryItem = components['schemas']['ServiceHistoryItem']
const props = defineProps<{ item: HistoryItem, large?: boolean }>()
const editing = defineModel<boolean>('editing', { default: false })
const emit = defineEmits<{ saved: [record: components['schemas']['ServiceRecord']] }>()

const FORMULA_SERVICES = /[染烫漂拉焗色护]/
const feedbackNames: Record<string, string> = { satisfied: '满意', neutral: '一般', unsatisfied: '不满意' }

const action = computed(() => {
  if (props.item.record) return { text: '编辑', label: `编辑${props.item.item.name}的记录` }
  return FORMULA_SERVICES.test(`${props.item.category?.name ?? ''} ${props.item.item.name}`)
    ? { text: '记录配方', label: `记录${props.item.item.name}的配方` }
    : { text: '记录发型', label: `记录${props.item.item.name}的发型/记录` }
})
const outcome = computed(() => {
  const record = props.item.record
  return [record?.result, record?.feedback && `反馈${feedbackNames[record.feedback]}`].filter(Boolean).join('，')
})
</script>

<template>
  <div :data-record-item="item.order_item_id">
    <CustomerServiceRecord v-if="editing" :item="item" @saved="emit('saved', $event)" @cancel="editing = false" />
    <template v-else>
      <div class="flex items-start gap-3">
        <component :is="large ? 'h3' : 'p'" class="min-w-0 flex-1 wrap-anywhere" :class="large ? 'text-item font-semibold' : 'text-base font-medium'">{{ item.item.name }}</component>
        <UButton size="sm" color="neutral" variant="ghost" :aria-label="action.label" @click="editing = true">{{ action.text }}</UButton>
        <slot />
      </div>
      <p v-if="item.record?.formula" class="whitespace-pre-wrap tabular-nums wrap-anywhere" :class="large ? 'mt-1 text-base' : 'text-sm'">{{ item.record.formula }}</p>
      <p v-if="outcome" class="mt-0.5 text-sm wrap-anywhere text-muted">{{ outcome }}</p>
    </template>
  </div>
</template>
