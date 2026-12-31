<script setup lang="ts">
import { ruleLabel, ruleValueText, settingIntegerError, switchValues } from '~/utils/settingsPages'

// 一条规则：左边名字，右边现在的值，点一下在原地展开来改；只有开和关的直接放开关，当天生效。
const props = defineProps<{ setting: Setting, open: boolean, place?: string }>()
const emit = defineEmits<{ toggle: [] }>()

const { today, editable, flash, reload } = useSettingsPage()
const api = useApi()
const toast = useToast()
const action = useGuardedAction()
const { busy: saving } = action

const label = computed(() => props.place ? props.setting.label : ruleLabel(props.setting.label))
const toggles = computed(() => switchValues(props.setting))
const on = computed(() => props.setting.value === toggles.value?.on)
const isCents = computed(() => props.setting.key.endsWith('_cents'))
const text = (value: unknown) => ruleValueText(props.setting, value)

const form = reactive({ choice: '', integer: 0 as number | '', time: '', text: '', open: '', close: '', from: '' })

function reset() {
  const s = props.setting
  if (s.kind === 'time_range') Object.assign(form, s.value as { open: string, close: string })
  else if (s.kind === 'choice') form.choice = s.value as string
  else if (s.kind === 'integer') form.integer = typeof s.value === 'number' ? s.value : ''
  else if (s.kind === 'text') form.text = String(s.value ?? '')
  else form.time = s.value as string
  form.from = today.value
}

watch(() => props.open, (open) => {
  action.invalidate()
  if (open) reset()
}, { immediate: true })

const integerError = computed(() => props.setting.kind === 'integer' ? settingIntegerError(props.setting, form.integer) : undefined)
const integerHelp = computed(() => {
  if (!isCents.value) return undefined
  const n = Number(form.integer)
  return Number.isFinite(n) && n > 0 ? `单位：分，相当于 ${yuan(n / 100)}` : '单位：分，0 为不限'
})
const invalid = computed(() => {
  const s = props.setting
  if (s.kind === 'integer') return !!integerError.value
  if (s.kind === 'time_range') return !!(timeError(form.open) || timeError(form.close))
  return s.kind === 'time' && !!timeError(form.time)
})

function value() {
  const s = props.setting
  if (s.kind === 'time_range') return { open: form.open, close: form.close }
  return s.kind === 'choice' ? form.choice : s.kind === 'integer' ? form.integer : s.kind === 'text' ? form.text : form.time
}

// 保存中不能再点，否则修改记录里多出一版。收起后才回来的结果只刷新列表。
async function change(next: unknown, from: string) {
  if (saving.value) return
  await action.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/change_setting', { body: { key: props.setting.key, value: next, effective_from: from } })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (current()) {
      toast.add({ title: `已保存，${data.effective_from} 起执行`, color: 'success' })
      if (props.open) emit('toggle')
    }
    void reload()
  }, 'hold')
}

function save() {
  if (!invalid.value) void change(value(), form.from)
}
</script>

<template>
  <div :data-setting="setting.key" class="border-b border-line transition-colors duration-700 last:border-0" :class="flash === setting.key && 'bg-row-hover'">
    <div v-if="toggles && editable" class="flex min-h-11 items-center gap-6 py-2.5 text-base">
      <span class="min-w-0 flex-1 font-medium">{{ label }}<span v-if="place" class="ms-2 text-meta font-normal text-dimmed" data-testid="setting-place">{{ place }}</span></span>
      <USwitch :model-value="on" :loading="saving" :aria-label="label" @update:model-value="v => change(v ? toggles!.on : toggles!.off, today)" />
    </div>
    <component
      :is="editable ? 'button' : 'div'"
      v-else
      :type="editable ? 'button' : undefined"
      class="flex min-h-11 items-center gap-6 py-2.5 text-start text-base"
      :class="editable ? ['-mx-3 w-[calc(100%+24px)] rounded-md px-3', !open && 'hover:bg-row-hover'] : 'w-full'"
      :aria-expanded="editable ? open : undefined"
      @click="editable && emit('toggle')"
    >
      <span class="min-w-0 flex-1 font-medium">{{ label }}<span v-if="place" class="ms-2 text-meta font-normal text-dimmed" data-testid="setting-place">{{ place }}</span></span>
      <span class="max-w-3/5 text-end tabular-nums wrap-anywhere">
        {{ text(setting.value) || '未填写' }}
        <span v-for="u in setting.upcoming" :key="u.effective_from" class="block text-meta text-dimmed">{{ u.effective_from }} 起改为 {{ text(u.value) }}</span>
      </span>
      <UIcon v-if="editable" name="i-lucide-chevron-down" class="size-4 shrink-0 text-dimmed transition-transform" :class="open && 'rotate-180'" aria-hidden="true" />
    </component>

    <FoldBox>
      <form v-if="open && editable && !toggles" class="edit-panel mb-3" :aria-label="`修改${setting.label}`" @submit.prevent="save" @keydown.esc.stop.prevent="emit('toggle')">
        <p v-if="setting.hint" class="max-w-140 text-sm text-pretty text-muted">{{ setting.hint }}</p>
        <div class="flex flex-wrap items-start gap-x-4 gap-y-4">
          <template v-if="setting.kind === 'time_range'">
            <UFormField label="开门" :error="timeError(form.open)" class="w-36"><TimeInput v-model="form.open" class="w-full" /></UFormField>
            <UFormField label="关门" :error="timeError(form.close)" class="w-36"><TimeInput v-model="form.close" class="w-full" /></UFormField>
          </template>
          <UFormField v-else-if="setting.kind === 'choice'" label="选项" :class="setting.options!.length > 3 ? 'w-64' : 'w-full'">
            <USelect v-if="setting.options!.length > 3" v-model="form.choice" aria-label="选项" :items="setting.options" value-key="value" label-key="label" class="w-full" />
            <MethodPicker v-else v-model="form.choice" label="选项" :items="setting.options!" />
          </UFormField>
          <UFormField v-else-if="setting.kind === 'integer'" :label="setting.label" :error="integerError" :help="integerHelp" class="w-48">
            <UInput v-model.number="form.integer" type="number" :min="setting.min" :max="setting.max" :step="1" class="w-full" />
          </UFormField>
          <UFormField v-else-if="setting.kind === 'text'" :label="setting.label" class="w-80"><UInput v-model="form.text" :maxlength="setting.max" :aria-label="setting.label" class="w-full" /></UFormField>
          <UFormField v-else label="时间" :error="timeError(form.time)" class="w-36"><TimeInput v-model="form.time" class="w-full" /></UFormField>
          <UFormField label="生效日期" class="w-44"><DateInput v-model="form.from" :min="today" class="w-full" /></UFormField>
        </div>
        <div class="flex items-center justify-end gap-2">
          <UButton v-if="!setting.is_default || setting.upcoming.length" size="sm" color="neutral" variant="ghost" :disabled="saving" class="me-auto" @click="change(null, form.from)">恢复默认：{{ text(setting.default) || '空' }}</UButton>
          <UButton size="sm" color="neutral" variant="ghost" :disabled="saving" @click="emit('toggle')">取消</UButton>
          <UButton type="submit" size="sm" :loading="saving" :disabled="invalid">保存</UButton>
        </div>
      </form>
    </FoldBox>
  </div>
</template>
