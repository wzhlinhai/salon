<script setup lang="ts">
import type { components } from '~/utils/api'
import type { Draft } from '~/utils/draftList'
import { digestLabel } from '~/composables/useMyReminders'
import { reminderLatest, reminderSubjectLink, reminderUnread, taskReminder, type InboxEntry, type SubjectLink } from '~/utils/inbox'

// 今天页的「待处理」（工单 #424）：要你确认的草稿在前，再是没看过的提醒，最后是我起草、等店长确认的；紧急和高风险的提到最前，点一个红点。
// 一条一行，先列 5 条；点开在原位看全、处理。非高风险草稿、未读提醒在行上就能办；紧急的给去办这件事的入口，高风险的先核对详情。已读和已处理收在最下面。
type Detail = components['schemas']['Detail']
const SHORT = 5

const api = useApi()
const { can } = useMe()
const { pending, staffName } = useDrafts()
const { groups, loaded, loadError, load } = useInbox()
const { marking, markRead } = useMyReminders()
const { busy: confirming, confirm } = useDraftDecision()
const { showConversation } = useAiChat()

interface Row {
  id: string
  entry: InboxEntry
  text: string
  tag?: string
  urgent?: boolean
  meta: string
  confirmDraft?: Draft
  readReminderId?: string
  link?: SubjectLink
  // 先点开看清楚再办的，按钮上写什么。
  review?: string
}

function draftRow(entry: InboxEntry & { kind: 'draft' }, meta: string): Row {
  const { draft } = entry
  return {
    id: draft.id,
    entry,
    text: draft.summary,
    tag: draft.high_risk ? '高风险' : undefined,
    urgent: draft.high_risk && draft.can_confirm,
    meta,
    confirmDraft: draft.can_confirm && !draft.high_risk ? draft : undefined,
    review: draft.can_confirm && draft.high_risk ? '核对详情' : undefined
  }
}

function reminderRow(entry: InboxEntry & { kind: 'reminder' }): Row {
  const { reminder: item, drafts } = entry
  const mine = drafts.filter(draft => draft.can_confirm)
  const task = taskReminder(item)
  const now = item.tier === 'now' && item.subject_kind !== 'digest' && !task
  const risky = mine.some(draft => draft.high_risk)
  const link = (now || task) && !mine.length ? reminderSubjectLink(item, can) ?? undefined : undefined
  return {
    id: item.id,
    entry,
    // 带着一张草稿的，要办的就是那张草稿。
    text: mine.length === 1 ? mine[0]!.summary : (item.replies.at(-1) ?? item).body,
    tag: item.subject_kind === 'digest' ? digestLabel(item) : risky ? '高风险' : task ? '定时任务' : now ? '紧急' : undefined,
    urgent: now || risky,
    meta: `门店 AI，${formatStamp(reminderLatest(item))}`,
    confirmDraft: mine.length === 1 && !risky ? mine[0] : undefined,
    link,
    review: risky || mine.length > 1 ? '核对详情' : now && !mine.length && !link ? '查看' : undefined,
    readReminderId: !now && !task && !mine.length && !item.request && reminderUnread(item) ? item.id : undefined
  }
}

const rows = computed<Row[]>(() => {
  const g = groups.value
  const out = [...g.confirm, ...g.reminders].map((entry) => {
    if (entry.kind === 'reminder') return reminderRow(entry)
    const who = staffName(entry.draft.initiator)
    return draftRow(entry, `${who ? `${who}交办` : '门店 AI 起草'}，${formatStamp(entry.draft.created_at)}`)
  })
  out.push(...g.mine.map(draft => draftRow({ kind: 'draft', draft }, `待店长确认，${formatStamp(draft.created_at)}`)))
  return [...out.filter(row => row.urgent), ...out.filter(row => !row.urgent)]
})
const all = ref(false)
const shown = computed(() => all.value ? rows.value : rows.value.slice(0, SHORT))

// —— 点开的那条 ——
// 草稿要看代码算的改前改后，点开才取详情；高风险的只在看到这些数字后才能确认。
const opened = ref('')
const details = ref<Record<string, Detail>>({})
const detailAction = useGuardedAction()

async function loadDetail(id: string) {
  await detailAction.post(() => api.POST('/api/ops/get_draft', { body: { id } }), (data) => {
    details.value = { ...details.value, [id]: data }
  })
}

// 定时任务的结果在 AI 面板里看，看了就算读过。
function openTaskResult(id: string, conversation: string) {
  void showConversation(conversation)
  void markRead(id)
}

function toggle(row: Row) {
  if (opened.value === row.id) {
    opened.value = ''
    return
  }
  opened.value = row.id
  if (row.entry.kind === 'draft') void loadDetail(row.entry.draft.id)
}

// 一行换成详情、详情取回来变长，都从原来的高度走过去。
const rowOf = (id?: string) => id ? document.querySelector<HTMLElement>(`[data-inbox="${CSS.escape(id)}"]`) : null
watch(opened, (now, before) => {
  for (const id of [now, before]) void easeHeight(rowOf(id))
})
watch(details, () => void easeHeight(rowOf(opened.value)))

// 点开着的草稿在别处被改过，重取：看到的就是要确认的。
watch(pending, (drafts) => {
  for (const draft of drafts) {
    const seen = details.value[draft.id]
    if (seen && seen.version !== draft.version) void loadDetail(draft.id)
  }
})

// —— 已读、已处理 ——
const seenOpen = ref(false)
const doneOpen = ref(false)
// 已处理的草稿越积越多，展开才取、按页往前翻（工单 #251）。
const done = useCursorList<Draft>(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_drafts', { body: { status: 'decided', before_id: beforeId } })
  return { data: data?.drafts, error }
})

function toggleDone() {
  doneOpen.value = !doneOpen.value
  if (doneOpen.value) void done.reload()
}

// 展开着的时候有草稿刚离开待确认，重取第一页；只是新起草的不重取，免得丢掉已翻过的页。
watch(() => pending.value.map(draft => draft.id), (now, before) => {
  const current = new Set(now)
  if (doneOpen.value && before.some(id => !current.has(id))) void done.reload()
})
</script>

<template>
  <BoxSection id="inbox" rows title="待处理" data-testid="home-inbox">
    <template v-if="groups.count" #aside>{{ groups.count }} 项</template>
    <LoadError v-if="!loaded && loadError" class="mt-3" whole title="待处理加载失败" :hint="loadError" @retry="load()" />
    <ListSkeleton v-else-if="!loaded" :rows="3" />
    <EmptyState v-else-if="!rows.length" title="暂无待处理" data-testid="inbox-empty" />
    <!-- 处理完的一条收掉，下面的跟上来。 -->
    <TransitionGroup v-else name="fold" type="transition" tag="ul" class="row-list [--row-inset:12px]" data-testid="inbox-rows" @before-leave="el => (el as HTMLElement).inert = true">
      <li v-for="row in shown" :key="row.id" class="-mx-3 rounded-md" :class="opened === row.id ? 'bg-row-hover' : 'hover:bg-row-hover'" :data-inbox="row.id">
        <div v-if="opened === row.id" class="px-3 py-2.5" data-testid="inbox-detail">
          <button type="button" class="tap-area float-right ms-4 flex items-center gap-1 text-meta text-muted hover:text-default" aria-expanded="true" @click="toggle(row)">收起<UIcon name="i-lucide-chevron-up" class="size-4" aria-hidden="true" /></button>
          <DraftCard v-if="row.entry.kind === 'draft'" :key="details[row.entry.draft.id]?.version" :draft="details[row.entry.draft.id] ?? row.entry.draft" :solid="!!details[row.entry.draft.id]" inline @open="toggle(row)" />
          <InboxReminder v-else :reminder="row.entry.reminder" :drafts="row.entry.drafts" :details="details" inline @open="loadDetail" />
        </div>
        <div v-else class="flex items-start gap-4 px-3">
          <button type="button" class="relative min-w-0 flex-1 py-2.5 text-start" aria-expanded="false" @click="toggle(row)">
            <i v-if="row.urgent" class="absolute top-4.5 -left-2.5 size-1.5 rounded-full bg-error" aria-hidden="true" />
            <strong class="line-clamp-2 text-base font-medium text-pretty">{{ row.text }}</strong>
            <span class="block text-meta text-muted tabular-nums">{{ [row.tag, row.meta].filter(Boolean).join('，') }}</span>
          </button>
          <UButton v-if="row.confirmDraft" size="sm" color="neutral" variant="ghost" class="mt-2.5 shrink-0" data-testid="home-inbox-confirm" :loading="confirming[row.confirmDraft.id]" @click="confirm(row.confirmDraft, { quietReload: true })">确认</UButton>
          <UButton v-else-if="row.readReminderId" size="sm" color="neutral" variant="ghost" class="mt-2.5 shrink-0" data-testid="home-inbox-read" :loading="marking[row.readReminderId]" @click="markRead(row.readReminderId)">标为已读</UButton>
          <UButton v-else-if="row.link?.conversation" size="sm" color="neutral" variant="ghost" class="mt-2.5 shrink-0" data-testid="home-inbox-conversation" @click="openTaskResult(row.id, row.link.conversation)">{{ row.link.label }}</UButton>
          <UButton v-else-if="row.link" :to="row.link.to" size="sm" color="neutral" variant="ghost" class="mt-2.5 shrink-0" data-testid="home-inbox-go">{{ row.link.label }}</UButton>
          <UButton v-else-if="row.review" size="sm" color="neutral" variant="ghost" class="mt-2.5 shrink-0" data-testid="home-inbox-review" @click="toggle(row)">{{ row.review }}</UButton>
        </div>
      </li>
    </TransitionGroup>

    <div v-if="loaded" class="mt-2 flex flex-wrap items-center gap-x-5">
      <ShowAll v-model="all" :total="rows.length" :short="SHORT" unit="项" data-testid="inbox-all" class="mt-0!" />
      <button v-if="groups.seen.length" type="button" class="unfold" :aria-expanded="seenOpen" data-testid="inbox-seen-toggle" @click="seenOpen = !seenOpen">已读 {{ groups.seen.length }}</button>
      <button type="button" class="unfold" :aria-expanded="doneOpen" data-testid="inbox-done-toggle" @click="toggleDone">已处理</button>
    </div>
    <FoldBox>
      <ul v-if="seenOpen && groups.seen.length" class="row-list" data-testid="inbox-seen">
        <template v-for="entry in groups.seen" :key="entry.kind === 'reminder' ? entry.reminder.id : entry.draft.id">
          <li v-if="entry.kind === 'reminder'" class="py-3"><InboxReminder :reminder="entry.reminder" :drafts="entry.drafts" :details="details" @open="loadDetail" /></li>
        </template>
      </ul>
    </FoldBox>
    <FoldBox>
      <div v-if="doneOpen" data-testid="inbox-done">
        <div v-if="done.items.value.length" class="row-list"><DraftCard v-for="draft in done.items.value" :key="draft.id" class="py-3" :draft="draft" inline /></div>
        <EmptyState v-else-if="!done.loading.value" title="暂无已处理草稿" />
        <UButton v-if="done.hasMore.value" :loading="done.loading.value" size="sm" color="neutral" variant="ghost" class="mt-2" data-testid="inbox-done-more" @click="done.loadMore">加载更多</UButton>
      </div>
    </FoldBox>
  </BoxSection>
</template>
