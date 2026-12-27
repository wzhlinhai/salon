<script setup lang="ts">
import type { components } from '~/utils/api'
import type { PositionRow } from '~/components/PositionRows.vue'

// 给还没设岗位的服务项目一次设好由谁做：上面定岗位，下面勾项目。没设岗位的项目，开单时选不了做的人，业绩记不到员工名下。
type Item = components['schemas']['Item']
const props = defineProps<{ items: Item[], positions: components['schemas']['Position'][] }>()
const emit = defineEmits<{ saved: [] }>()

const api = useApi()
const toast = useToast()
const editor = useModalForm()
const { open, saving } = editor
const rows = ref<PositionRow[]>([])
// 打开那一刻的名单：存到一半列表重读，也不会少掉几行。
const listed = shallowRef<Item[]>([])
const picked = ref<Record<string, boolean>>({})

const chosen = computed(() => listed.value.filter(item => picked.value[item.id]))
const every = computed({
  get: () => chosen.value.length === listed.value.length ? true : chosen.value.length ? 'indeterminate' as const : false,
  set: (value) => {
    picked.value = Object.fromEntries(listed.value.map(item => [item.id, value === true]))
  }
})
const blocked = computed(() => {
  if (!rows.value.length || rows.value.some(row => !row.position_id)) return '请选择岗位'
  return chosen.value.length ? '' : '请选择项目'
})

function start() {
  editor.begin(() => {
    listed.value = props.items
    picked.value = Object.fromEntries(props.items.map(item => [item.id, true]))
    rows.value = [{ _key: 1, position_id: '', required: true, share_percent: '' }]
  })
}

// 接口一次只改一个项目：逐个存，中途失败就停下，已存的留着，剩下的还勾着可以再存。
async function save() {
  await editor.save(async (current) => {
    const positions = positionInputs(rows.value)
    let done = 0
    let failure = ''
    for (const item of chosen.value) {
      const { data, error } = await api.POST('/api/ops/update_item', { body: { ...itemInput(item), positions } })
      if (!data) {
        failure = errorText(error)
        break
      }
      picked.value[item.id] = false
      done++
    }
    if (done) emit('saved')
    if (failure) toast.add({ title: done ? `已设置 ${done} 个，其余未保存` : '岗位未保存', description: failure, color: 'error' })
    else toast.add({ title: `已设置 ${done} 个项目的岗位`, color: 'success' })
    if (current() && !failure) open.value = false
  })
}

defineExpose({ start })
</script>

<template>
  <FormModal
    v-model:open="open"
    title="设置项目岗位"
    description="开单时按岗位选做的人，业绩和提成记到选中的员工。"
    :ui="{ content: 'sm:max-w-[600px]' }"
    submit-label="保存"
    :loading="saving"
    :blocked="blocked"
    @submit="save"
  >
    <FieldGroup label="岗位"><PositionRows v-model="rows" :positions="positions" /></FieldGroup>
    <section aria-label="项目">
      <UCheckbox v-model="every" :label="`未设置岗位的项目，已选 ${chosen.length} / ${listed.length}`" />
      <div class="mt-3 grid gap-x-6 gap-y-2.5 sm:grid-cols-2">
        <UCheckbox v-for="item in listed" :key="item.id" v-model="picked[item.id]" :label="item.name" :ui="{ label: 'font-normal' }" />
      </div>
    </section>
  </FormModal>
</template>
