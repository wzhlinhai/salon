<script setup lang="ts">
import type { components } from '~/utils/api'
import { roleSentence, type PermGroup } from '~/utils/roles'

// 一个角色的权限：在名单里原地展开来改。自己没有的权限不能授予别人（ADR-0009），直接禁用；后端同样会拒绝。
type Role = components['schemas']['Role']
type Def = components['schemas']['Def']
type Grant = components['schemas']['GrantSpec']
interface Row { on: boolean, scope: 'self' | 'store', days: string }

// focus：从对照表的格子点进来时，滚到那一项并亮一下。changed 用函数不用事件：收起以后才回来的保存也要刷新名单。
const props = defineProps<{ role: Role | null, groups: PermGroup[], focus?: string, changed: () => void }>()
const emit = defineEmits<{ close: [], remove: [] }>()

const api = useApi()
const toast = useToast()
const { me } = useMe()
const saveAction = useGuardedAction()
const { busy: saving } = saveAction
const defs = computed(() => props.groups.flatMap(g => g.defs))
const title = computed(() => props.role ? `编辑「${props.role.name}」` : '新建角色')

const name = ref(props.role?.name ?? '')
const nameError = ref('')
const rows = reactive<Record<string, Row>>(Object.fromEntries(defs.value.map((d) => {
  const g = props.role?.permissions.find(p => p.permission === d.name)
  return [d.name, { on: !!g, scope: (g?.scope as 'self' | 'store') ?? 'store', days: g?.window_days == null ? '' : String(g.window_days) }]
})))
const daysErrors = reactive<Record<string, string>>({})
const root = useTemplateRef<HTMLElement>('root')
const lit = ref('')
let timer: ReturnType<typeof setTimeout> | undefined

watch(() => props.focus, async (perm) => {
  if (!perm) return
  await nextTick()
  root.value?.querySelector(`[data-perm="${perm}"]`)?.scrollIntoView({ block: 'center', behavior: 'smooth' })
  lit.value = perm
  clearTimeout(timer)
  timer = setTimeout(() => {
    lit.value = ''
  }, 1800)
}, { immediate: true })
onMounted(() => {
  if (!props.role) root.value?.querySelector('input')?.focus()
})
onBeforeUnmount(() => clearTimeout(timer))

function mine(permission: string) {
  return !!me.value && (me.value.is_owner || me.value.permissions.some(p => p.permission === permission))
}

const grants = computed<Grant[]>(() => defs.value.filter(d => rows[d.name]?.on).map((d) => {
  const r = rows[d.name]!
  return {
    permission: d.name,
    scope: d.scoped ? r.scope : undefined,
    window_days: d.windowed && /^\d+$/.test(r.days) ? Number(r.days) : undefined
  }
}))
const usable = (list: Def[]) => list.filter(d => mine(d.name))
const allOn = (list: Def[]) => usable(list).every(d => rows[d.name]?.on)

// 整组开关只动自己有的权限；自己没有的保持原样。
function toggleGroup(list: Def[]) {
  const on = !allOn(list)
  for (const d of usable(list)) rows[d.name]!.on = on
}

const scopeItems = [{ label: '全店', value: 'store' }, { label: '本人', value: 'self' }] as const

async function save() {
  if (saving.value) return
  const saved = name.value.trim()
  nameError.value = saved ? '' : '请填写角色名称'
  const bad = defs.value.filter(d => d.windowed && rows[d.name]?.on && rows[d.name]!.days !== '' && !/^\d+$/.test(rows[d.name]!.days))
  for (const d of defs.value) daysErrors[d.name] = bad.includes(d) ? '天数须为非负整数或留空' : ''
  if (nameError.value || bad.length) {
    await nextTick()
    root.value?.querySelector<HTMLInputElement>(nameError.value ? 'input' : `[data-perm="${bad[0]!.name}"] input`)?.focus()
    return
  }
  await saveAction.run(async (current) => {
    const permissions = grants.value
    const { data, error } = props.role
      ? await api.POST('/api/ops/update_role', { body: { role_id: props.role.id, name: saved, permissions } })
      : await api.POST('/api/ops/create_role', { body: { name: saved, permissions } })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (current()) {
      toast.add({ title: `${props.role ? '已更新' : '已新建'}角色「${saved}」`, color: 'success' })
      emit('close')
    }
    props.changed()
  }, 'hold')
}
</script>

<template>
  <form ref="root" class="edit-panel" :aria-label="title" @submit.prevent="save" @keydown.esc.stop.prevent="emit('close')">
    <div class="flex flex-wrap items-start gap-x-6 gap-y-3">
      <UFormField label="角色名称" :error="nameError || undefined" class="w-56"><UInput v-model="name" aria-label="角色名称" class="w-full" @update:model-value="nameError = ''" /></UFormField>
      <p class="min-w-60 flex-1 pt-6 text-sm text-pretty text-muted" data-testid="role-sentence">{{ roleSentence(grants, groups) }}</p>
    </div>
    <div class="columns-1 gap-x-10 lg:columns-2">
      <section v-for="g in groups" :key="g.key" class="mb-6 break-inside-avoid">
        <div class="flex min-h-9 items-center gap-2">
          <h4 class="text-base font-semibold">{{ g.label }}</h4>
          <UButton class="ms-auto" size="xs" color="neutral" variant="ghost" :aria-label="`${g.label}${allOn(g.defs) ? '全不选' : '全选'}`" @click="toggleGroup(g.defs)">{{ allOn(g.defs) ? '全不选' : '全选' }}</UButton>
        </div>
        <div v-for="d in g.defs" :key="d.name" class="flex min-h-10 flex-wrap items-center gap-x-3 gap-y-1 border-b border-line last:border-0 py-1 transition-colors duration-700" :class="lit === d.name && 'bg-page'" :data-perm="d.name">
          <label :for="`perm-${d.name}`" class="flex-1 text-sm" :class="!rows[d.name]?.on && 'text-muted'">{{ d.label }}</label>
          <template v-if="rows[d.name]?.on">
            <div v-if="d.scoped" class="flex gap-0.5 rounded-full bg-page p-0.5 text-meta" role="group" :aria-label="`${d.label}的范围`">
              <button v-for="s in scopeItems" :key="s.value" type="button" class="min-h-6 rounded-full px-2.5 transition-colors" :class="rows[d.name]!.scope === s.value ? 'bg-panel font-medium' : 'text-muted hover:text-default'" :aria-pressed="rows[d.name]!.scope === s.value" :disabled="!mine(d.name)" @click="rows[d.name]!.scope = s.value">{{ s.label }}</button>
            </div>
            <UInput v-if="d.windowed" v-model="rows[d.name]!.days" size="sm" inputmode="numeric" placeholder="不限" :aria-label="`${d.label}的天数`" :color="daysErrors[d.name] ? 'error' : undefined" :highlight="!!daysErrors[d.name]" :aria-invalid="daysErrors[d.name] ? 'true' : undefined" :disabled="!mine(d.name)" class="w-24" @update:model-value="daysErrors[d.name] = ''"><template #trailing>天内</template></UInput>
          </template>
          <USwitch :id="`perm-${d.name}`" v-model="rows[d.name]!.on" size="sm" :disabled="!mine(d.name)" :aria-label="d.label" @update:model-value="daysErrors[d.name] = ''" />
          <p v-if="daysErrors[d.name]" role="alert" class="w-full text-end text-xs text-error">{{ daysErrors[d.name] }}</p>
        </div>
      </section>
    </div>
    <div class="flex items-center justify-end gap-2">
      <UButton v-if="role" size="sm" color="neutral" variant="ghost" class="me-auto" @click="emit('remove')">删除角色</UButton>
      <UButton size="sm" color="neutral" variant="ghost" @click="emit('close')">取消</UButton>
      <UButton type="submit" size="sm" :loading="saving">保存</UButton>
    </div>
  </form>
</template>
