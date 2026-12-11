<script setup lang="ts">
import type { Draft } from '~/composables/useDrafts'
import { digestLabel, type MyReminder } from '~/composables/useMyReminders'
import { reminderUnread } from '~/utils/inbox'
import { requestOptionLabel } from '~/utils/requestOptions'

// 待处理里的一条 AI 提醒：一件事一条，后续接在下面一道竖线里；汇总带上的原通知折叠。
// 这条提醒带出的草稿接在正文下面：本人能确认的画成草稿卡，等别人确认的只写一行。
// 门店 AI 在这件事上交办给本人、还没处理的，正文下面给处理入口（工单 #421）：要选的点选项，只是通知的点「办好了」，
// 可以顺手留一句说明。说明只记在交办上，不会发给门店 AI。
const props = defineProps<{ reminder: MyReminder, drafts?: Draft[] }>()
const emit = defineEmits<{ open: [id: string] }>()

const { can } = useMe()
const { marking, markRead, load } = useMyReminders()
const api = useApi()
const toast = useToast()

const note = ref('')
// 正在提交的选项；inform 用空串。
const answering = ref<string | null>(null)

const requestPrompt = computed(() => {
  const kind = props.reminder.request?.kind
  if (kind === 'review') return '待审批'
  if (kind === 'ask') return '待回复'
  return '交办事项'
})

async function answer(choice?: string) {
  const request = props.reminder.request
  if (!request || answering.value !== null) return
  answering.value = choice ?? ''
  try {
    const text = note.value.trim()
    const { data, error } = await api.POST('/api/ops/answer_my_request', {
      body: { id: request.id, choice, note: text || undefined }
    })
    if (!data) {
      toast.add({ title: errorText(error), color: 'error' })
      // 别处已经处理过、或交办已关：照服务端重读，处理入口跟着消失。
      await load({ quiet: true })
      return
    }
    toast.add({ title: '已处理', color: 'success' })
    note.value = ''
    await load({ quiet: true })
  } finally {
    answering.value = null
  }
}

const unread = computed(() => reminderUnread(props.reminder))
const confirmable = computed(() => (props.drafts ?? []).filter(draft => draft.can_confirm))
const waiting = computed(() => (props.drafts ?? []).filter(draft => !draft.can_confirm))

// 这件事在哪个页面办：团购券在收银页关联单据。汇总带上的通知里有团购券时同样给这个入口。
const subjectLink = computed(() => {
  const item = props.reminder
  const coupon = item.subject_kind === 'coupon_redemption' || item.notifications.some(n => n.subject_kind === 'coupon_redemption')
  if (coupon && can('order.create') && can('groupbuy.redeem')) return { to: '/cashier', label: '去收银关联' }
  if (item.subject_kind === 'trend_brief' && can('report.view')) return { to: '/reports/trends', label: '去看简报' }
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
      <span v-if="unread" class="font-semibold text-default">未读</span>
    </p>
    <p class="mt-1 text-sm text-pretty" :class="unread ? 'font-semibold' : 'text-muted'">{{ reminder.body }}</p>
    <ol v-if="reminder.replies.length" class="mt-2 space-y-2 border-s-2 border-default ps-3">
      <li v-for="reply in reminder.replies" :key="reply.id" class="text-sm">
        <span class="block text-meta text-muted tabular-nums">{{ formatStamp(reply.sent_at) }}</span>
        <span class="text-pretty" :class="reply.read_at ? '' : 'font-semibold'">{{ reply.body }}</span>
      </li>
    </ol>
    <details v-if="reminder.notifications.length" class="mt-2" data-testid="digest-notifications">
      <summary class="cursor-pointer text-meta text-muted">查看原通知（{{ reminder.notifications.length }} 条）</summary>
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
    <div v-if="reminder.request" class="mt-3 space-y-2 rounded-card bg-elevated px-3 py-3" data-testid="reminder-request">
      <p class="text-meta text-muted">{{ requestPrompt }}</p>
      <UInput
        v-model="note"
        size="sm"
        class="w-full"
        maxlength="200"
        placeholder="说明（选填）"
        aria-label="说明"
        :disabled="answering !== null"
      />
      <div class="flex flex-wrap gap-1">
        <template v-if="reminder.request.kind === 'inform'">
          <UButton size="sm" color="neutral" variant="soft" :loading="answering === ''" :disabled="answering !== null" @click="answer()">标记完成</UButton>
        </template>
        <template v-else>
          <UButton
            v-for="option in reminder.request.options"
            :key="option"
            size="sm"
            color="neutral"
            variant="outline"
            :loading="answering === option"
            :disabled="answering !== null"
            @click="answer(option)"
          >
            {{ requestOptionLabel(option) }}
          </UButton>
        </template>
      </div>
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
        标为已读
      </UButton>
    </div>
  </article>
</template>
