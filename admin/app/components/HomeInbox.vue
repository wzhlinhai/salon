<script setup lang="ts">
import { digestLabel } from '~/composables/useMyReminders'
import { reminderLatest } from '~/utils/inbox'

// 首页的「待处理」（工单 #424）：要你确认的草稿在前，再是没看过的提醒，最后是我起草、等店长确认的；
// 一条一张浅灰小卡，最多 5 条，点开到待处理页。标题旁的数和侧栏同一口径（不含等别人确认的）。都没有时整块不出。
const { groups } = useInbox()
const { staffName } = useDrafts()

interface Row { id: string, text: string, tag?: { label: string, tone: string }, meta: string }

const rows = computed<Row[]>(() => {
  const out: Row[] = []
  for (const entry of groups.value.confirm) {
    if (entry.kind === 'draft') {
      const who = staffName(entry.draft.initiator)
      out.push({ id: entry.draft.id, text: entry.draft.summary, meta: `${who ? `${who}吩咐` : '门店 AI 起草'} · ${formatStamp(entry.draft.created_at)}` })
    } else {
      for (const draft of entry.drafts.filter(d => d.can_confirm)) {
        out.push({ id: draft.id, text: draft.summary, meta: `门店 AI 提醒后起草 · ${formatStamp(draft.created_at)}` })
      }
    }
  }
  for (const entry of groups.value.reminders) {
    if (entry.kind !== 'reminder') continue
    const item = entry.reminder
    const latest = item.replies.at(-1) ?? item
    const tag = item.subject_kind === 'digest'
      ? { label: digestLabel(item), tone: 'bg-tag-gray' }
      : item.tier === 'now' ? { label: '要马上处理', tone: 'bg-tag-yellow' } : undefined
    out.push({ id: item.id, text: latest.body, tag, meta: `门店 AI · ${formatStamp(reminderLatest(item))}` })
  }
  for (const draft of groups.value.mine) {
    out.push({ id: draft.id, text: draft.summary, meta: `等店长确认 · ${formatStamp(draft.created_at)}` })
  }
  return out
})
const shown = computed(() => rows.value.slice(0, 5))
</script>

<template>
  <section v-if="rows.length" data-testid="home-inbox" class="min-w-0">
    <header class="mb-2 flex items-baseline gap-2">
      <h2 class="text-base font-semibold">待处理</h2>
      <span v-if="groups.count" class="text-meta text-dimmed tabular-nums">{{ groups.count }}</span>
      <NuxtLink to="/inbox" class="tap-area ms-auto inline-flex items-center text-meta text-muted hover:text-default">
        全部<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" />
      </NuxtLink>
    </header>
    <ul class="flex flex-col gap-2">
      <li v-for="row in shown" :key="row.id">
        <NuxtLink to="/inbox" class="flex gap-2 rounded-card bg-elevated px-4 py-3 hover:bg-accented">
          <AiMark class="mt-0.5 size-4 shrink-0" />
          <span class="min-w-0">
            <span class="block text-sm text-pretty">{{ row.text }}</span>
            <span class="flex flex-wrap items-center gap-x-2 text-meta text-muted tabular-nums">
              <span v-if="row.tag" class="tag" :class="row.tag.tone">{{ row.tag.label }}</span>
              <span>{{ row.meta }}</span>
            </span>
          </span>
        </NuxtLink>
      </li>
    </ul>
  </section>
</template>
