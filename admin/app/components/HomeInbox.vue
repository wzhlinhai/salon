<script setup lang="ts">
import type { Draft } from '~/utils/draftList'
import { digestLabel } from '~/composables/useMyReminders'
import { reminderLatest, reminderUnread } from '~/utils/inbox'

// 首页的「待处理」（工单 #424）：要你确认的草稿在前，再是没看过的提醒，最后是我起草、等店长确认的；
// 一条一行、细线分开，最多 5 条，点开到待处理页。非高风险草稿可以就地确认，未读提醒可以标已读。
// 高风险和紧急的在前面点一个红点。
const { groups } = useInbox()
const { staffName } = useDrafts()
const { marking, markRead } = useMyReminders()
const { busy: confirming, confirm } = useDraftDecision()

interface Row {
  id: string
  text: string
  tag?: string
  urgent?: boolean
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
        tag: entry.draft.high_risk ? '高风险' : undefined,
        urgent: entry.draft.high_risk,
        meta: `${who ? `${who}交办` : '门店 AI 起草'}，${formatStamp(entry.draft.created_at)}`,
        confirmDraft: entry.draft.can_confirm && !entry.draft.high_risk ? entry.draft : undefined
      })
    } else {
      for (const draft of entry.drafts.filter(d => d.can_confirm)) {
        out.push({
          id: draft.id,
          text: draft.summary,
          tag: draft.high_risk ? '高风险' : undefined,
          urgent: draft.high_risk,
          meta: `门店 AI 提醒后起草，${formatStamp(draft.created_at)}`,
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
      ? digestLabel(item)
      : item.tier === 'now' ? '紧急' : undefined
    out.push({
      id: item.id,
      text: latest.body,
      tag,
      urgent: item.tier === 'now' && item.subject_kind !== 'digest',
      meta: `门店 AI，${formatStamp(reminderLatest(item))}`,
      readReminderId: reminderUnread(item) ? item.id : undefined
    })
  }
  for (const draft of groups.value.mine) {
    out.push({ id: draft.id, text: draft.summary, meta: `待店长确认，${formatStamp(draft.created_at)}` })
  }
  return out
})
// 紧急的排最前，其余保持原顺序。
const shown = computed(() => [...rows.value.filter(row => row.urgent), ...rows.value.filter(row => !row.urgent)].slice(0, 5))
</script>

<template>
  <HomeWidget title="待处理" :to="rows.length ? '/inbox' : undefined" :link-label="groups.count > shown.length ? `全部 ${groups.count} 项` : '全部'" data-testid="home-inbox">
    <EmptyState v-if="!rows.length" class="mt-3" title="暂无待处理" />
    <ul v-else class="mt-1">
      <li v-for="row in shown" :key="row.id" class="flex items-start gap-4 border-b border-line py-3.5 last:border-0">
        <NuxtLink to="/inbox" class="group relative min-w-0 flex-1">
          <i v-if="row.urgent" class="absolute top-2 -left-3.5 size-1.5 rounded-full bg-error" aria-hidden="true" />
          <strong class="line-clamp-2 text-base font-medium text-pretty underline-offset-4 group-hover:underline">{{ row.text }}</strong>
          <span class="mt-0.5 block text-meta text-dimmed tabular-nums">{{ [row.tag, row.meta].filter(Boolean).join('，') }}</span>
        </NuxtLink>
        <UButton v-if="row.confirmDraft" size="sm" color="neutral" variant="ghost" class="shrink-0" data-testid="home-inbox-confirm" :loading="confirming[row.confirmDraft.id]" @click="confirm(row.confirmDraft, { quietReload: true })">确认</UButton>
        <UButton v-else-if="row.readReminderId" size="sm" color="neutral" variant="ghost" class="shrink-0" data-testid="home-inbox-read" :loading="marking[row.readReminderId]" @click="markRead(row.readReminderId)">已读</UButton>
        <UButton v-else to="/inbox" size="sm" color="neutral" variant="ghost" class="shrink-0">查看</UButton>
      </li>
    </ul>
  </HomeWidget>
</template>
