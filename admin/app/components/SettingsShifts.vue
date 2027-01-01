<script setup lang="ts">
import type { components } from '~/utils/api'

// 班次：店里有哪几个班，和晚几分钟算迟到。谁上哪个班在员工那一页指定。
type Schema = components['schemas']
const api = useApi()
const toast = useToast()
const shifts = ref<Schema['Shift'][]>([])
const showStopped = ref(false)
const active = computed(() => shifts.value.filter(s => s.active))
const stopped = computed(() => shifts.value.filter(s => !s.active))
const { loading, error, load } = usePageLoad({
  keep: { name: 'settings-shifts', refs: { shifts } },
  fetch: () => [api.POST('/api/ops/list_shifts', { body: {} })],
  apply: ([result]) => {
    shifts.value = result.data!.entries
  },
  hasData: () => shifts.value.length > 0
})
onMounted(load)

const createShiftForm = useModalForm()
const { open: createShiftOpen, saving: createShiftSaving } = createShiftForm
const newShift = reactive({ name: '', start_time: '', end_time: '' })

function openCreateShift() {
  createShiftForm.begin(() => {
    Object.assign(newShift, { name: '', start_time: '', end_time: '' })
  })
}

function saveShift() {
  if (timeError(newShift.start_time) || timeError(newShift.end_time)) return
  return createShiftForm.post(
    () => api.POST('/api/ops/create_shift', { body: { ...newShift } }),
    () => {
      createShiftOpen.value = false
      toast.add({ title: '班次已新建', color: 'success' })
    },
    { onSaved: () => void load() }
  )
}

const deactivateForm = useModalForm()
const { open: deactivateOpen, saving: deactivateSaving } = deactivateForm
const deactivateTarget = ref<Schema['Shift']>()

function askDeactivate(shift: Schema['Shift']) {
  deactivateForm.begin(() => {
    deactivateTarget.value = shift
  })
}

function deactivateShift() {
  return deactivateForm.post(
    () => api.POST('/api/ops/deactivate_shift', { body: { id: deactivateTarget.value!.id } }),
    () => {
      deactivateOpen.value = false
      toast.add({ title: '已停用', color: 'success' })
    },
    { onSaved: () => void load() }
  )
}
</script>

<template>
  <div>
    <SettingsHead title="班次">
      <PrimaryAction><UButton @click="openCreateShift">新建班次</UButton></PrimaryAction>
    </SettingsHead>
    <div class="space-y-6">
      <BoxSection rows data-testid="shifts-table" :aria-busy="loading">
        <ListView :loading="loading" :error="error" :empty="!shifts.length" :rows="3" error-title="班次加载失败" empty-title="暂无班次" @retry="load()">
          <ul>
            <li v-for="shift in active" :key="shift.id" class="flex min-h-11 items-center gap-6 border-b border-line last:border-0 text-base" :data-shift="shift.name">
              <span class="min-w-0 flex-1 truncate font-medium">{{ shift.name }}</span>
              <span class="tabular-nums">{{ shift.start_time }}–{{ shift.end_time }}</span>
              <UButton size="sm" color="neutral" variant="ghost" @click="askDeactivate(shift)">停用</UButton>
            </li>
          </ul>
          <template v-if="stopped.length">
            <button type="button" class="unfold mt-2" :aria-expanded="showStopped" @click="showStopped = !showStopped">{{ showStopped ? '收起已停用' : `已停用 ${stopped.length} 个` }}</button>
            <FoldBox>
              <ul v-if="showStopped" class="text-dimmed" data-testid="stopped-shifts">
                <li v-for="shift in stopped" :key="shift.id" class="flex min-h-11 items-center gap-6 border-b border-line last:border-0 text-base" :data-shift="shift.name">
                  <span class="min-w-0 flex-1 truncate">{{ shift.name }}</span>
                  <span class="tabular-nums">{{ shift.start_time }}–{{ shift.end_time }}</span>
                </li>
              </ul>
            </FoldBox>
          </template>
        </ListView>
      </BoxSection>
      <SettingBlock section="shifts" block="attendance" title="迟到和早退" />
    </div>

    <FormModal v-model:open="createShiftOpen" title="新建班次" description="班次时间创建后不可修改。" submit-label="新建" :loading="createShiftSaving" @submit="saveShift">
      <UFormField label="名称"><UInput v-model="newShift.name" :maxlength="20" class="w-full" /></UFormField>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <UFormField label="上班时间" :error="timeError(newShift.start_time)"><TimeInput v-model="newShift.start_time" class="w-full" /></UFormField>
        <UFormField label="下班时间" :error="timeError(newShift.end_time)"><TimeInput v-model="newShift.end_time" class="w-full" /></UFormField>
      </div>
    </FormModal>

    <FormModal v-model:open="deactivateOpen" :title="`停用班次「${deactivateTarget?.name ?? ''}」？`" body-class="" submit-label="停用" submit-color="error" :loading="deactivateSaving" @submit="deactivateShift">
      <p>已指定的员工继续执行，停用后不可再指定。</p>
    </FormModal>
  </div>
</template>
