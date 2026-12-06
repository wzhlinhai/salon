<script setup lang="ts">
import { analysisSummary, type AiAnalysis, type AiAnalysisImage } from '~/utils/aiAnalysis'

const props = defineProps<{ conversationId: string, analysis: AiAnalysis }>()

// 图要带登录令牌取，<img> 直接写地址带不上：取成 blob 再给 <img>。组件卸载时中止没取完的、放掉取到的。
const urls = ref<Record<string, string>>({})
const failed = ref<Record<string, boolean>>({})
const zoomed = ref<AiAnalysisImage | null>(null)
const controller = new AbortController()

async function loadImage(image: AiAnalysisImage) {
  failed.value[image.id] = false
  const base = useRuntimeConfig().public.apiBase as string
  const token = getToken()
  try {
    const res = await fetch(`${base}/api/ai/conversations/${props.conversationId}/images/${image.id}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
      signal: controller.signal
    })
    if (!res.ok) throw new Error(String(res.status))
    const blob = await res.blob()
    if (controller.signal.aborted) return
    urls.value[image.id] = URL.createObjectURL(blob)
  } catch {
    if (!controller.signal.aborted) failed.value[image.id] = true
  }
}

// 没取到的图点一下重取，取到的点一下放大。
function pick(image: AiAnalysisImage) {
  if (urls.value[image.id]) zoomed.value = image
  else if (failed.value[image.id]) void loadImage(image)
}

onMounted(() => {
  for (const image of props.analysis.images) void loadImage(image)
})

onBeforeUnmount(() => {
  controller.abort()
  for (const url of Object.values(urls.value)) URL.revokeObjectURL(url)
})

const zoomOpen = computed({
  get: () => zoomed.value !== null,
  set: (v: boolean) => {
    if (!v) zoomed.value = null
  }
})
</script>

<template>
  <div class="space-y-2" data-testid="ai-analysis">
    <div v-if="analysis.images.length" class="flex flex-wrap gap-2">
      <button
        v-for="image in analysis.images"
        :key="image.id"
        type="button"
        class="block overflow-hidden rounded-md border border-default bg-default"
        :aria-label="urls[image.id] ? `放大看：${image.title}` : failed[image.id] ? `重新读图：${image.title}` : `正在读图：${image.title}`"
        :disabled="!urls[image.id] && !failed[image.id]"
        data-testid="ai-analysis-image"
        @click="pick(image)"
      >
        <img v-if="urls[image.id]" :src="urls[image.id]" :alt="image.title" class="block max-h-48 max-w-full object-contain">
        <span v-else class="flex h-24 w-40 items-center justify-center px-2 text-center text-meta text-muted">{{ failed[image.id] ? '图没有读出来，点一下再试' : '正在读图…' }}</span>
      </button>
    </div>
    <details class="group">
      <summary class="flex cursor-pointer list-none items-center gap-1 text-meta text-muted hover:text-default" data-testid="ai-analysis-summary">
        <UIcon name="i-lucide-chevron-right" class="size-3.5 shrink-0 transition-transform group-open:rotate-90" aria-hidden="true" />
        {{ analysisSummary(analysis) }}
      </summary>
      <div class="mt-2 space-y-2 ps-4.5">
        <p class="text-meta text-muted">写的代码</p>
        <pre class="max-h-80 overflow-auto rounded-md bg-elevated p-2 font-mono text-xs whitespace-pre" data-testid="ai-analysis-code">{{ analysis.code }}</pre>
        <p class="text-meta text-muted">跑出来的结果<template v-if="analysis.truncated">（太长，只留了前面一段）</template></p>
        <pre class="max-h-80 overflow-auto rounded-md bg-elevated p-2 font-mono text-xs whitespace-pre-wrap break-words" data-testid="ai-analysis-output">{{ analysis.output || '（没有输出）' }}</pre>
      </div>
    </details>
    <UModal v-model:open="zoomOpen" :title="zoomed?.title ?? ''" description="AI 分析时画的图" :ui="{ content: 'sm:max-w-4xl' }">
      <template #body>
        <img v-if="zoomed && urls[zoomed.id]" :src="urls[zoomed.id]" :alt="zoomed.title" class="mx-auto block max-h-[75vh] max-w-full object-contain" data-testid="ai-analysis-zoomed">
      </template>
    </UModal>
  </div>
</template>
