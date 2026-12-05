<script setup lang="ts">
import type { components } from '~/utils/api'
import { memoryVersionLabel } from '~/utils/aiMemory'

// 一份记忆文件以前的样子（工单 #549）：每次覆盖、整理、删除、恢复前的内容都留了一版，展开能看，看中了恢复成那一版。
// 恢复本身也会先把现在的内容留一版，所以恢复错了还能再恢复回来。
type Version = components['schemas']['AIMemoryVersion']

const props = defineProps<{ scope: 'store' | 'me', path: string, title: string }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ restored: [scope: 'store' | 'me', path: string, content: string] }>()

const api = useApi()
const toast = useToast()
const guard = useRequestGuard()

const versions = ref<Version[]>()
const loadError = ref('')
const contents = ref<Record<string, string>>({})
const reading = ref<Record<string, boolean>>({})
const restoring = ref('')

async function load() {
  const current = guard.next()
  versions.value = undefined
  loadError.value = ''
  contents.value = {}
  reading.value = {}
  const { data, error } = await api.POST('/api/ops/list_ai_memory_versions', { body: { scope: props.scope, path: props.path } })
  if (!current()) return
  if (!data) {
    loadError.value = errorText(error)
    return
  }
  versions.value = data.versions
}

watch(open, (value) => {
  if (value) void load()
}, { immediate: true })

async function toggle(version: Version, event: Event) {
  if (!(event.target as HTMLDetailsElement).open || !version.existed || version.id in contents.value || reading.value[version.id]) return
  const current = guard.hold()
  reading.value[version.id] = true
  try {
    const { data, error } = await api.POST('/api/ops/get_ai_memory_version', { body: { scope: props.scope, id: version.id } })
    if (!current()) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    contents.value[version.id] = data.content
  } finally {
    reading.value[version.id] = false
  }
}

// 恢复成功就告诉页面，哪怕弹窗已经关掉或换了另一份文件：服务端已经改了，页面得跟上；
// 只有关弹窗和提示要看这次请求是否还作数。
async function restore(version: Version) {
  if (restoring.value) return
  const current = guard.hold()
  const scope = props.scope
  restoring.value = version.id
  try {
    const { data, error } = await api.POST('/api/ops/restore_ai_memory_version', { body: { scope, id: version.id } })
    if (!data) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    emit('restored', scope, data.path, data.content)
    if (!current()) return
    open.value = false
    toast.add({ title: '已恢复成这一版，AI 以后按它来' })
  } finally {
    restoring.value = ''
  }
}
</script>

<template>
  <UModal v-model:open="open" :title="`「${title}」以前的样子`" description="每次改动前的内容都留着，看中了可以恢复成那一版。">
    <template #body>
      <ListSkeleton v-if="!versions && !loadError" />
      <LoadError v-else-if="!versions" title="以前的版本没有读出来" :hint="loadError" @retry="load()" />
      <EmptyState v-else-if="!versions.length" title="还没有以前的版本" hint="这份记忆改过、整理过或删过之后，改之前的样子会留在这里。" />
      <ul v-else class="divide-y divide-default border-y border-default" data-testid="memory-versions">
        <li v-for="version in versions" :key="version.id" class="group py-2" :data-memory-version="version.id">
          <details @toggle="toggle(version, $event)">
            <summary class="flex cursor-pointer items-center gap-2 text-sm">
              <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-muted transition-transform group-has-[details[open]]:rotate-90" aria-hidden="true" />
              <span class="min-w-0 flex-1 truncate">{{ memoryVersionLabel(version) }}</span>
              <span class="shrink-0 text-meta text-muted tabular-nums">{{ formatStamp(version.created_at) }}</span>
            </summary>
            <div class="mt-2 ps-6">
              <p v-if="!version.existed" class="text-meta text-muted">那次之前这份文件已经删掉了，没有可恢复的内容。</p>
              <p v-else-if="reading[version.id]" class="text-meta text-muted">正在读…</p>
              <template v-else-if="version.id in contents">
                <p class="mb-1 text-meta text-muted">这是那次改动之前的样子：</p>
                <pre class="whitespace-pre-wrap break-words font-sans text-sm text-pretty" data-testid="memory-version-content">{{ contents[version.id] || '（空的）' }}</pre>
              </template>
              <p v-else class="text-meta text-muted">没读出来，收起再展开试一次。</p>
              <div v-if="version.existed && version.id in contents" class="mt-2">
                <UButton size="sm" color="neutral" variant="outline" :aria-label="`恢复成这一版：${memoryVersionLabel(version)} ${formatStamp(version.created_at)}`" :loading="restoring === version.id" :disabled="!!restoring && restoring !== version.id" @click="restore(version)">恢复成这一版</UButton>
              </div>
            </div>
          </details>
        </li>
      </ul>
    </template>
  </UModal>
</template>
