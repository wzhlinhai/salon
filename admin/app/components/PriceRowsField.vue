<script setup lang="ts">
// 可增删的「下拉选目标 + 价格输入」多行字段组（项目与价格的级别价、会员价）。
export interface PriceRow { _key: number, target_id: string, price: string }

defineProps<{
  label: string
  rows: PriceRow[]
  options: { label: string, value: string }[]
  rowTestid: string
  selectPrefix: string
  selectPlaceholder: string
  pricePrefix: string
  removeLabel: string
  addLabel: string
  // 按行报错，键是 price-<行号>。
  errors?: Record<string, string>
}>()

defineEmits<{ add: [], remove: [index: number] }>()
</script>

<template>
  <FieldGroup :label="label">
    <div v-for="(row, index) in rows" :key="row._key" class="flex flex-wrap items-center gap-2" :data-testid="rowTestid" :data-field="`price-${row._key}`">
      <USelect v-model="row.target_id" :aria-label="`${selectPrefix}${index + 1}`" :items="options" :placeholder="selectPlaceholder" class="min-w-0 flex-1" />
      <UInput v-model="row.price" :aria-label="`${pricePrefix}${index + 1}`" inputmode="decimal" class="w-32" />
      <UButton color="error" variant="ghost" icon="i-lucide-x" :aria-label="removeLabel" @click="$emit('remove', index)" />
      <p v-if="errors?.[`price-${row._key}`]" role="alert" class="basis-full text-meta text-error">{{ errors[`price-${row._key}`] }}</p>
    </div>
    <UButton color="neutral" class="self-start text-muted hover:text-default" variant="ghost" @click="$emit('add')">{{ addLabel }}</UButton>
  </FieldGroup>
</template>
