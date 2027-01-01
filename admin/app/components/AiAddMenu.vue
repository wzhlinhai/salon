<script setup lang="ts">
import { FILE_ACCEPT, IMAGE_ACCEPT, type AiSkill } from '~/utils/aiAttachment'

// AI 输入框左下角的「＋」：加图片、加文件、选技能。
const { disabled = false } = defineProps<{ disabled?: boolean }>()
const emit = defineEmits<{ files: [files: File[]], skill: [skill: AiSkill], refocus: [] }>()

const api = useApi()
const picker = useTemplateRef<HTMLInputElement>('picker')
const skills = ref<AiSkill[]>([])
const loadError = ref('')
const loaded = ref(false)

// 每次打开重新取：店里的流程可能刚批准或停用。
async function load(open: boolean) {
  if (!open) return
  loadError.value = ''
  try {
    const { data, error } = await api.POST('/api/ops/list_ai_skills', { body: {} })
    if (data) {
      skills.value = data.skills
      loaded.value = true
    } else {
      loadError.value = errorText(error)
    }
  } catch (error) {
    loadError.value = errorText(error)
  }
}

function choose(accept: string) {
  const el = picker.value
  if (!el) return
  el.accept = accept
  el.click()
}

function onPicked(event: Event) {
  const el = event.target as HTMLInputElement
  const files = [...el.files ?? []]
  // 清掉，下次选同一个文件也算。
  el.value = ''
  if (files.length) emit('files', files)
}

// 菜单收起时默认把焦点还给「＋」，会盖过输入框；选了技能接着要打字，焦点交给输入框。
let picked = false

function pick(skill: AiSkill) {
  picked = true
  emit('skill', skill)
}

function onCloseAutoFocus(event: Event) {
  if (!picked) return
  picked = false
  event.preventDefault()
  emit('refocus')
}

const skillItems = computed(() => {
  if (loadError.value) return [{ label: loadError.value, disabled: true }]
  if (!loaded.value) return [{ label: '加载中…', disabled: true }]
  const item = (skill: AiSkill) => ({ label: skill.title, description: skill.summary, onSelect: () => pick(skill) })
  const own = skills.value.filter(s => s.store).map(item)
  const builtin = skills.value.filter(s => !s.store).map(item)
  return own.length ? [[{ label: '本店流程', type: 'label' as const }, ...own], [{ label: '系统自带', type: 'label' as const }, ...builtin]] : [builtin]
})

const items = computed(() => [
  [
    { label: '图片', description: '原样发给 AI，别拍到顾客手机号', icon: 'i-lucide-image', onSelect: () => choose(IMAGE_ACCEPT) },
    { label: '文件', description: 'Excel、CSV、文本，手机号会打码', icon: 'i-lucide-paperclip', onSelect: () => choose(FILE_ACCEPT) }
  ],
  [{ label: '技能', icon: 'i-lucide-list-checks', children: skillItems.value }]
])
</script>

<template>
  <div>
    <input ref="picker" type="file" multiple hidden data-testid="ai-file-input" @change="onPicked">
    <UDropdownMenu :items="items" :content="{ side: 'top', align: 'start', onCloseAutoFocus }" :ui="{ content: 'w-72', itemDescription: 'text-xs' }" @update:open="load">
      <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-plus" aria-label="添加图片、文件或技能" title="添加图片、文件或技能" :disabled="disabled" data-testid="ai-add" />
    </UDropdownMenu>
  </div>
</template>
