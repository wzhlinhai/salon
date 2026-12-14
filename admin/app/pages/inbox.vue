<script setup lang="ts">
import type { components } from '~/utils/api'

// 待处理（工单 #424）：AI 起草等你确认的草稿和门店 AI 写给你的提醒放在一处，分组规则见 utils/inbox.ts。
definePageMeta({ title: '待处理', width: 'narrow', art: 'tray' })

type DraftDetail = components['schemas']['Detail']
type Draft = components['schemas']['Draft']

const api = useApi()
const toast = useToast()
const { drafts, pending, staffName } = useDrafts()
const { groups, loaded, loadError, load } = useInbox()

// 已处理的草稿（确认、拒绝、过期）收在最底下，最新的在前，方便回头查。越积越多，所以展开时才取、按页往前翻（工单 #251）。
const done = useCursorList<Draft>(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_drafts', { body: { status: 'decided', before_id: beforeId } })
  return { data: data?.drafts, error }
})
const doneOpen = ref(false)
watch(doneOpen, (open) => {
  if (open) void done.reload()
})
// 展开着的时候有草稿刚离开待确认，重取第一页，它就出现在最上面；只是新起草的不重取，免得丢掉已翻过的页。
watch(() => pending.value.map(draft => draft.id), (now, before) => {
  if (!doneOpen.value) return
  const current = new Set(now)
  if (before.some(id => !current.has(id))) void done.reload()
})

const empty = computed(() => {
  const g = groups.value
  return !g.confirm.length && !g.reminders.length && !g.seen.length && !g.mine.length
})

// 详情：右侧滑出，显示预览和每次修改。
const detailOpen = ref(false)
const detail = ref<DraftDetail | null>(null)
const detailGuard = useRequestGuard()

async function openDetail(id: string) {
  detail.value = null
  detailOpen.value = true
  await loadDetail(id)
}

async function loadDetail(id: string) {
  const current = detailGuard.next()
  const { data, error } = await api.POST('/api/ops/get_draft', { body: { id } })
  if (!current()) return
  if (!data) {
    toast.add({ title: errorText(error), color: 'error' })
    detailOpen.value = false
    return
  }
  detail.value = data
}

watch(detailOpen, (value) => {
  if (!value) detailGuard.invalidate()
})

// 列表刷新后，打开着的草稿若被改过或已处理，重取详情：预览和记录跟上，也不会按旧版本确认。
watch(drafts, (rows) => {
  const shownDetail = detail.value
  if (!detailOpen.value || !shownDetail) return
  const latest = rows.find(row => row.id === shownDetail.id)
  if (latest && (latest.version !== shownDetail.version || latest.status !== shownDetail.status)) void loadDetail(shownDetail.id)
})

const eventLabels: Record<string, string> = {
  created: '起草',
  modified: '修改',
  confirmed: '确认',
  rejected: '拒绝',
  expired: '过期'
}

onMounted(() => load())
</script>

<template>
  <div class="space-y-10">
    <ListSkeleton v-if="!loaded && !loadError" />
    <LoadError v-else-if="!loaded" title="待处理加载失败" :hint="loadError" @retry="load()" />
    <EmptyState
      v-else-if="empty"
      title="没有要处理的事"
      data-testid="inbox-empty"
    />
    <template v-else>
      <section v-if="groups.confirm.length" data-testid="inbox-confirm">
        <header class="mb-3 flex items-baseline gap-2">
          <h2 class="text-base font-semibold">待确认</h2>
          <span class="text-meta text-dimmed tabular-nums">{{ groups.confirm.length }}</span>
        </header>
        <ul class="space-y-6">
          <li v-for="entry in groups.confirm" :key="entry.kind === 'draft' ? entry.draft.id : entry.reminder.id">
            <DraftCard v-if="entry.kind === 'draft'" :draft="entry.draft" @open="openDetail" />
            <InboxReminder v-else :reminder="entry.reminder" :drafts="entry.drafts" @open="openDetail" />
          </li>
        </ul>
      </section>

      <section v-if="groups.reminders.length" data-testid="inbox-reminders">
        <header class="mb-1 flex items-baseline gap-2">
          <h2 class="text-base font-semibold">提醒</h2>
          <span class="text-meta text-dimmed tabular-nums">{{ groups.reminders.length }}</span>
        </header>
        <ul class="divide-y divide-default border-y border-default">
          <li v-for="entry in groups.reminders" :key="entry.kind === 'reminder' ? entry.reminder.id : entry.draft.id" class="py-3">
            <InboxReminder v-if="entry.kind === 'reminder'" :reminder="entry.reminder" :drafts="entry.drafts" @open="openDetail" />
          </li>
        </ul>
      </section>

      <section v-if="groups.mine.length" data-testid="inbox-mine">
        <header class="mb-1 flex items-baseline gap-2">
          <h2 class="text-base font-semibold">我发起的</h2>
          <span class="text-meta text-dimmed">等店长确认</span>
        </header>
        <div class="grid gap-3 md:grid-cols-2">
          <DraftCard v-for="draft in groups.mine" :key="draft.id" :draft="draft" @open="openDetail" />
        </div>
      </section>

      <details v-if="groups.seen.length" class="group" data-testid="inbox-seen">
        <summary class="flex cursor-pointer list-none items-center gap-1 text-sm font-semibold [&::-webkit-details-marker]:hidden">
          <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-muted transition-transform group-open:rotate-90" aria-hidden="true" />
          <span>已读 <span class="text-meta font-normal text-dimmed tabular-nums">{{ groups.seen.length }}</span></span>
        </summary>
        <ul class="mt-1 divide-y divide-default border-y border-default">
          <li v-for="entry in groups.seen" :key="entry.kind === 'reminder' ? entry.reminder.id : entry.draft.id" class="py-3">
            <InboxReminder v-if="entry.kind === 'reminder'" :reminder="entry.reminder" :drafts="entry.drafts" @open="openDetail" />
          </li>
        </ul>
      </details>
    </template>

    <details v-if="loaded" class="group" data-testid="inbox-done" @toggle="doneOpen = ($event.target as HTMLDetailsElement).open">
      <summary class="flex cursor-pointer list-none items-center gap-1 text-sm font-semibold [&::-webkit-details-marker]:hidden">
        <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-muted transition-transform group-open:rotate-90" aria-hidden="true" />
        <span>已处理</span>
      </summary>
      <div v-if="done.items.value.length" class="mt-3 grid gap-3 md:grid-cols-2">
        <DraftCard v-for="draft in done.items.value" :key="draft.id" :draft="draft" @open="openDetail" />
      </div>
      <EmptyState v-else-if="!done.loading.value" class="mt-1" title="还没有处理过的草稿。" />
      <UButton v-if="done.hasMore.value" :loading="done.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" data-testid="inbox-done-more" @click="done.loadMore">加载更多</UButton>
    </details>

    <USlideover v-model:open="detailOpen" :modal="false" side="right" title="草稿详情" :ui="{ content: 'max-w-md' }">
      <template #body>
        <div v-if="detail" class="space-y-6" data-testid="draft-detail">
          <DraftCard :draft="detail" />
          <section class="space-y-2">
            <h3 class="text-sm font-medium text-muted">记录</h3>
            <ul class="divide-y divide-default border-y border-default text-sm">
              <li v-for="event in detail.events" :key="event.id" class="flex gap-3 py-2">
                <span class="w-10 shrink-0">{{ eventLabels[event.kind] ?? event.kind }}</span>
                <span class="truncate text-muted">{{ staffName(event.actor_id) }}</span>
                <span class="ms-auto shrink-0 text-muted tabular-nums">{{ formatStamp(event.at) }}</span>
              </li>
            </ul>
          </section>
        </div>
        <div v-else role="status" aria-live="polite" class="flex justify-center py-8">
          <UIcon name="i-lucide-loader-circle" class="size-5 animate-spin text-muted" aria-hidden="true" />
          <span class="sr-only">加载中</span>
        </div>
      </template>
    </USlideover>
  </div>
</template>
