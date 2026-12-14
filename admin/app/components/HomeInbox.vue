<script setup lang="ts">
import type { Draft } from '~/composables/useDrafts'
import { digestLabel } from '~/composables/useMyReminders'
import { reminderLatest, reminderUnread } from '~/utils/inbox'

// 首页的「待处理」（工单 #424）：要你确认的草稿在前，再是没看过的提醒，最后是我起草、等店长确认的；
// 一条一张浅灰小卡，最多 5 条，点开到待处理页。非高风险草稿支持安静的行内一键确认，未读提醒支持行内标已读。
// 标题旁的数和侧栏同一口径（不含等别人确认的）。都没有时整块不出。
const api = useApi()
const toast = useToast()
const { me } = useMe()
const { groups } = useInbox()
const { load: loadDrafts, staffName } = useDrafts()
const { marking, markRead } = useMyReminders()
const { refresh: refreshChat } = useAiChat()

const confirming = ref<Record<string, boolean>>({})

interface Row {
  id: string
  text: string
  tag?: { label: string, tone: string }
  meta: string
  confirmDraft?: Draft
  readReminderId?: string
}

const rows = computed<Row[]>(() => {
  const out: Row[] = []
  for (const entry of groups.value.confirm) {
    if (entry.kind === 'draft') {
      const who = staffName(entry.draft.initiator)
      out.push({
        id: entry.draft.id,
        text: entry.draft.summary,
        tag: entry.draft.high_risk ? { label: '高风险', tone: 'bg-tag-red' } : undefined,
        meta: `${who ? `${who}交办` : '门店 AI 起草'} · ${formatStamp(entry.draft.created_at)}`,
        confirmDraft: entry.draft.can_confirm && !entry.draft.high_risk ? entry.draft : undefined
      })
    } else {
      for (const draft of entry.drafts.filter(d => d.can_confirm)) {
        out.push({
          id: draft.id,
          text: draft.summary,
          tag: draft.high_risk ? { label: '高风险', tone: 'bg-tag-red' } : undefined,
          meta: `门店 AI 提醒后起草 · ${formatStamp(draft.created_at)}`,
          confirmDraft: !draft.high_risk ? draft : undefined
        })
      }
    }
  }
  for (const entry of groups.value.reminders) {
    if (entry.kind !== 'reminder') continue
    const item = entry.reminder
    const latest = item.replies.at(-1) ?? item
    const tag = item.subject_kind === 'digest'
      ? { label: digestLabel(item), tone: 'bg-tag-gray' }
      : item.tier === 'now' ? { label: '紧急', tone: 'bg-tag-yellow' } : undefined
    out.push({
      id: item.id,
      text: latest.body,
      tag,
      meta: `门店 AI · ${formatStamp(reminderLatest(item))}`,
      readReminderId: reminderUnread(item) ? item.id : undefined
    })
  }
  for (const draft of groups.value.mine) {
    out.push({ id: draft.id, text: draft.summary, meta: `等店长确认 · ${formatStamp(draft.created_at)}` })
  }
  return out
})
const shown = computed(() => rows.value.slice(0, 5))

// 首页行内一键确认：带上当前草稿版本（DraftCard 同款版本校验），防旧版本误确认；无论成败都在 finally 复位并刷新列表。
async function confirmInline(draft: Draft) {
  const staffId = me.value?.staff.id
  if (!staffId || confirming.value[draft.id]) return
  confirming.value[draft.id] = true
  try {
    const { data, error } = await api.POST('/api/ops/confirm_draft', {
      body: { id: draft.id, version: draft.version }
    })
    if (me.value?.staff.id !== staffId) return
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      return
    }
    toast.add({ title: '已确认', color: 'success' })
    notifyDataChanged(data.changes)
    void refreshChat()
  } catch (e) {
    if (me.value?.staff.id === staffId) toast.add({ title: errorText(e), color: 'error' })
  } finally {
    confirming.value[draft.id] = false
    if (me.value?.staff.id === staffId) void loadDrafts({ quiet: true })
  }
}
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
      <li v-for="row in shown" :key="row.id" class="flex items-center gap-2 rounded-card bg-elevated px-4 py-3 hover:bg-accented">
        <NuxtLink to="/inbox" class="flex min-w-0 flex-1 gap-2">
          <AiMark class="mt-0.5 size-4 shrink-0" />
          <span class="min-w-0">
            <span class="block text-sm text-pretty">{{ row.text }}</span>
            <span class="flex flex-wrap items-center gap-x-2 text-meta text-muted tabular-nums">
              <span v-if="row.tag" class="tag" :class="row.tag.tone">{{ row.tag.label }}</span>
              <span>{{ row.meta }}</span>
            </span>
          </span>
        </NuxtLink>
        <UButton
          v-if="row.confirmDraft"
          size="xs"
          color="neutral"
          variant="soft"
          class="shrink-0"
          data-testid="home-inbox-confirm"
          :loading="confirming[row.confirmDraft.id]"
          @click="confirmInline(row.confirmDraft)"
        >
          确认
        </UButton>
        <UButton
          v-else-if="row.readReminderId"
          size="xs"
          color="neutral"
          variant="ghost"
          class="shrink-0"
          data-testid="home-inbox-read"
          :loading="marking[row.readReminderId]"
          @click="markRead(row.readReminderId)"
        >
          已读
        </UButton>
      </li>
    </ul>
  </section>
</template>
