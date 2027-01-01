<script setup lang="ts">
import type { AiAttachment, PendingAttachment } from '~/utils/aiAttachment'

// 一句话带的图片和文件：输入框里（removable）能去掉，发出去以后图片能点开看大图。
const { items, removable = false } = defineProps<{ items: readonly (AiAttachment | PendingAttachment)[], removable?: boolean }>()
const emit = defineEmits<{ remove: [item: PendingAttachment] }>()

// 图要带登录令牌取，<img> 直接写地址带不上：取成 blob 再给 <img>。组件卸载时中止没取完的、放掉取到的。
const urls = ref<Record<string, string>>({})
const failed = ref<Record<string, boolean>>({})
const asked = new Set<string>()
const controller = new AbortController()
const zoomed = ref<{ name: string, url: string } | null>(null)

async function loadImage(id: string) {
  asked.add(id)
  failed.value[id] = false
  const token = getToken()
  try {
    const res = await fetch(`${useRuntimeConfig().public.apiBase}/api/ai/attachments/${id}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
      signal: controller.signal
    })
    if (!res.ok) throw new Error(String(res.status))
    const blob = await res.blob()
    if (controller.signal.aborted) return
    urls.value[id] = URL.createObjectURL(blob)
  } catch {
    if (!controller.signal.aborted) failed.value[id] = true
  }
}

watch(() => items.filter(item => item.kind === 'image' && item.id).map(item => item.id!), (ids) => {
  for (const id of ids) if (!asked.has(id)) void loadImage(id)
}, { immediate: true })

onBeforeUnmount(() => {
  controller.abort()
  for (const url of Object.values(urls.value)) URL.revokeObjectURL(url)
})

const itemKey = (item: AiAttachment | PendingAttachment) => 'key' in item ? item.key : item.id
const isPending = (item: AiAttachment | PendingAttachment): item is PendingAttachment => 'key' in item

// 没取到的图点一下重取，取到的点一下放大。
function pick(item: AiAttachment | PendingAttachment) {
  if (!item.id) return
  const url = urls.value[item.id]
  if (url) zoomed.value = { name: item.name, url }
  else if (failed.value[item.id]) void loadImage(item.id)
}

function imageLabel(item: AiAttachment | PendingAttachment) {
  if (item.id && urls.value[item.id]) return `查看大图：${item.name}`
  return item.id && failed.value[item.id] ? `重新加载图片：${item.name}` : `图片加载中：${item.name}`
}

const zoomOpen = computed({
  get: () => zoomed.value !== null,
  set: (value: boolean) => {
    if (!value) zoomed.value = null
  }
})
</script>

<template>
  <ul class="flex flex-wrap gap-2" data-testid="ai-attachments">
    <li v-for="item in items" :key="itemKey(item)" class="group/file relative" data-testid="ai-attachment">
      <button
        v-if="item.kind === 'image'"
        type="button"
        class="grid size-16 place-items-center overflow-hidden rounded-md border border-line bg-fill focus-visible:outline-2 focus-visible:outline-primary"
        :aria-label="imageLabel(item)"
        :disabled="!item.id || (!urls[item.id] && !failed[item.id])"
        @click="pick(item)"
      >
        <img v-if="item.id && urls[item.id]" :src="urls[item.id]" :alt="item.name" class="size-full object-cover">
        <UIcon v-else :name="item.id && failed[item.id] ? 'i-lucide-image-off' : 'i-lucide-loader-circle'" class="size-4 text-muted" :class="item.id && failed[item.id] ? '' : 'animate-spin'" aria-hidden="true" />
      </button>
      <div v-else class="flex h-16 max-w-56 items-center gap-2 rounded-md bg-fill px-3" :class="removable ? 'pe-8' : ''">
        <UIcon :name="item.id ? 'i-lucide-file-text' : 'i-lucide-loader-circle'" class="size-4 shrink-0 text-muted" :class="item.id ? '' : 'animate-spin'" aria-hidden="true" />
        <span class="min-w-0 text-sm">
          <span class="block truncate text-default" :title="item.name">{{ item.name }}</span>
          <span v-if="item.truncated" class="block text-xs text-muted">太长，AI 只读前面一部分</span>
        </span>
      </div>
      <UButton
        v-if="removable && isPending(item)"
        color="neutral"
        variant="solid"
        size="xs"
        icon="i-lucide-x"
        :aria-label="`去掉 ${item.name}`"
        class="absolute end-1 top-1 rounded-full"
        :ui="{ leadingIcon: 'size-3', base: 'size-5 justify-center p-0' }"
        @click="emit('remove', item)"
      />
    </li>
    <UModal v-model:open="zoomOpen" :title="zoomed?.name ?? ''" :ui="{ content: 'sm:max-w-4xl' }">
      <template #body>
        <img v-if="zoomed" :src="zoomed.url" :alt="zoomed.name" class="mx-auto block max-h-[75vh] max-w-full object-contain" data-testid="ai-attachment-zoomed">
      </template>
    </UModal>
  </ul>
</template>
