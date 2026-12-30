<script setup lang="ts">
import { blockItems, ratioName, settingIntegerError } from '~/utils/settingsPages'

// 各支付方式业绩比例：几种支付方式并成一张小表，原地一起改，一个生效日期，只交改了的那几项。
const { settings, today, editable, flash, reload } = useSettingsPage()
const api = useApi()
const toast = useToast()
const ratios = computed(() => blockItems(settings.value, 'commission', 'ratios'))
const modal = useModalForm()
const { open, saving } = modal
const form = reactive<Record<string, number | ''>>({})
const from = ref('')

// 一格不合规就不交整批，不能默默跳过这一格。
const invalid = computed(() => ratios.value.some(s => settingIntegerError(s, form[s.key])))
const changes = computed(() => invalid.value ? [] : ratios.value.filter(s => form[s.key] !== s.value).map(s => ({ key: s.key, value: form[s.key] })))

function edit() {
  modal.begin(() => {
    for (const s of ratios.value) form[s.key] = typeof s.value === 'number' ? s.value : ''
    from.value = today.value
  })
}

async function save() {
  if (!changes.value.length) return
  const count = changes.value.length
  const date = from.value
  await modal.post(
    () => api.POST('/api/ops/change_settings', { body: { effective_from: date, changes: changes.value } }),
    () => {
      toast.add({ title: `已保存 ${count} 项，${date} 起执行`, color: 'success' })
      open.value = false
    },
    { onSaved: () => void reload() }
  )
}

const box = useTemplateRef<HTMLElement>('box')
watch(open, () => void easeHeight(box.value))
</script>

<template>
  <section v-if="ratios.length" ref="box" data-setting="performance_ratios">
    <header class="flex min-h-8 items-center gap-2">
      <h3 class="me-auto text-lead font-semibold">各支付方式计入业绩</h3>
      <UButton v-if="editable && !open" size="sm" color="neutral" variant="ghost" aria-label="修改各支付方式业绩比例" @click="edit">修改</UButton>
    </header>
    <form v-if="open" class="edit-panel" aria-label="修改各支付方式业绩比例" @submit.prevent="save" @keydown.esc.stop.prevent="open = false">
      <div class="grid grid-cols-2 gap-4 sm:grid-cols-4">
        <UFormField v-for="s in ratios" :key="s.key" :data-ratio="s.key" :label="ratioName(s.label)" :error="settingIntegerError(s, form[s.key])">
          <UInput v-model.number="form[s.key]" type="number" :min="s.min" :max="s.max" :step="1" class="w-full" :aria-label="`${ratioName(s.label)}比例`"><template #trailing>%</template></UInput>
        </UFormField>
        <UFormField label="生效日期"><DateInput v-model="from" :min="today" class="w-full" /></UFormField>
      </div>
      <div class="flex items-center justify-end gap-2">
        <UButton size="sm" color="neutral" variant="ghost" :disabled="saving" @click="open = false">取消</UButton>
        <UButton type="submit" size="sm" :loading="saving" :disabled="!changes.length || !from">保存</UButton>
      </div>
    </form>
    <dl v-else class="grid grid-cols-2 gap-x-12 sm:grid-cols-2" data-testid="ratio-table">
      <div v-for="s in ratios" :key="s.key" :data-setting="s.key" class="flex min-h-11 items-center justify-between gap-6 border-b border-line py-2.5 text-base" :class="flash === s.key && 'bg-row-hover'">
        <dt class="font-medium">{{ ratioName(s.label) }}</dt>
        <dd class="text-end tabular-nums">{{ s.value }}%<span v-for="u in s.upcoming" :key="u.effective_from" class="block text-meta text-dimmed">{{ u.effective_from }} 起改为 {{ u.value }}%</span></dd>
      </div>
    </dl>
  </section>
</template>
