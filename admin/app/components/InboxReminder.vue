<script setup lang="ts">
import type { Draft } from '~/composables/useDrafts'
import { digestLabel, type MyReminder } from '~/composables/useMyReminders'
import { reminderUnread } from '~/utils/inbox'

// 待处理里的一条 AI 提醒：一件事一条，后续接在下面一道竖线里；汇总带上的原通知折叠。
// 这条提醒带出的草稿接在正文下面：本人能确认的画成草稿卡，等别人确认的只写一行。
const props = defineProps<{ reminder: MyReminder, drafts?: Draft[] }>()
const emit = defineEmits<{ open: [id: string] }>()

const { can } = useMe()
const { marking, markRead } = useMyReminders()

const unread = computed(() => reminderUnread(props.reminder))
const confirmable = computed(() => (props.drafts ?? []).filter(draft => draft.can_confirm))
const waiting = computed(() => (props.drafts ?? []).filter(draft => !draft.can_confirm))

// 这件事在哪个页面办：团购券在收银页关联单据。汇总带上的通知里有团购券时同样给这个入口。
const subjectLink = computed(() => {
  const item = props.reminder
  const coupon = item.subject_kind === 'coupon_redemption' || item.notifications.some(n => n.subject_kind === 'coupon_redemption')
  if (coupon && can('order.create') && can('groupbuy.redeem')) return { to: '/cashier', label: '去收银关联' }
  return null
})
</script>

<template>
  <article :data-reminder="reminder.id" data-testid="inbox-reminder">
    <p class="flex flex-wrap items-center gap-x-2 text-meta text-muted tabular-nums">
      <AiMark class="size-4 shrink-0" />
      <span v-if="reminder.subject_kind === 'digest'" class="tag bg-tag-gray">{{ digestLabel(reminder) }}</span>
      <span v-else-if="reminder.tier === 'now'" class="tag bg-tag-yellow">要马上处理</span>
      <span>门店 AI · {{ formatStamp(reminder.sent_at) }}</span>
      <span v-if="unread" class="font-semibold text-default">没看过</span>
    </p>
    <p class="mt-1 text-sm text-pretty" :class="unread ? 'font-semibold' : 'text-muted'">{{ reminder.body }}</p>
    <ol v-if="reminder.replies.length" class="mt-2 space-y-2 border-s-2 border-default ps-3">
      <li v-for="reply in reminder.replies" :key="reply.id" class="text-sm">
        <span class="block text-meta text-muted tabular-nums">{{ formatStamp(reply.sent_at) }}</span>
        <span class="text-pretty" :class="reply.read_at ? '' : 'font-semibold'">{{ reply.body }}</span>
      </li>
    </ol>
    <details v-if="reminder.notifications.length" class="mt-2" data-testid="digest-notifications">
      <summary class="cursor-pointer text-meta text-muted">看原通知（{{ reminder.notifications.length }} 条）</summary>
      <ol class="mt-2 space-y-2 border-s-2 border-default ps-3">
        <li v-for="n in reminder.notifications" :key="n.id" class="text-sm">
          <span class="block text-meta text-muted tabular-nums">{{ formatStamp(n.sent_at) }}</span>
          <span class="text-pretty">{{ n.body }}</span>
        </li>
      </ol>
    </details>
    <ul v-if="waiting.length" class="mt-2 space-y-1" data-testid="reminder-waiting-drafts">
      <li v-for="draft in waiting" :key="draft.id" class="flex flex-wrap items-center gap-x-2 text-meta text-muted">
        <span class="tag bg-tag-pink">草稿</span>
        <button type="button" class="text-default hover:underline" @click="emit('open', draft.id)">{{ draft.summary }}</button>
        <span>等店长确认</span>
      </li>
    </ul>
    <div v-if="confirmable.length" class="mt-3 grid gap-3 md:grid-cols-2">
      <DraftCard v-for="draft in confirmable" :key="draft.id" :draft="draft" @open="emit('open', $event)" />
    </div>
    <div v-if="subjectLink || unread" class="mt-2 flex gap-1">
      <UButton v-if="subjectLink" :to="subjectLink.to" size="sm" color="neutral" variant="outline">{{ subjectLink.label }}</UButton>
      <UButton
        v-if="unread"
        size="sm"
        color="neutral"
        variant="ghost"
        data-testid="reminder-read"
        :loading="marking[reminder.id]"
        @click="markRead(reminder.id)"
      >
        知道了
      </UButton>
    </div>
  </article>
</template>
