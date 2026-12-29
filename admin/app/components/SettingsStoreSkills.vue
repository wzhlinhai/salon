<script setup lang="ts">
import {
  canDisableProposal,
  canReviewProposal,
  canWithdrawProposal,
  formatSkillRuns,
  groupSkillProposals,
  replacedSkill,
  runeLength,
  SKILL_LIMITS,
  SKILL_RUN_OPTIONS,
  SKILL_SOURCE_LABELS,
  SKILL_STATUS_LABELS,
  syncPendingOpenState,
  validateReviewReason,
  validateSkillDraft,
  type SkillProposal,
  type SkillRun
} from '~/utils/storeSkills'

// 门店 SOP 技能建议卡：全员可看、可提议新 SOP 或提议修改已生效的、可撤回本人待审建议；只有老板可批准、驳回和停用。
// 建议卡获批后进入本店生效技能集；待审、已驳回、已撤回、已停用的不生效。
const api = useApi()
const toast = useToast()
const { me } = useMe()

const owner = computed(() => !!me.value?.is_owner)
const staffId = computed(() => me.value?.staff.id ?? '')

const loaded = ref(false)
const loadError = ref('')
const proposals = ref<SkillProposal[]>([])
const guard = useRequestGuard()

const grouped = computed(() => groupSkillProposals(proposals.value))
const SHORT = 10
const allApproved = ref(false)
const allArchived = ref(false)
const archivedOpen = ref(false)
const pendingOpen = ref<Record<string, boolean>>({})

async function load(forceOpenId?: string) {
  const current = guard.next()
  const { data, error } = await api.POST('/api/ops/list_store_skill_proposals', { body: {} })
  if (!current()) return
  if (!data) {
    const message = errorText(error)
    if (loaded.value) toast.add({ title: message, color: 'error' })
    else loadError.value = message
    return
  }
  proposals.value = data.proposals
  pendingOpen.value = syncPendingOpenState(
    pendingOpen.value,
    grouped.value.pending.map(item => item.id),
    forceOpenId
  )
  loadError.value = ''
  loaded.value = true
}

function onPendingToggle(id: string, event: Event) {
  pendingOpen.value = { ...pendingOpen.value, [id]: (event.target as HTMLDetailsElement).open }
}

onMounted(() => void load())
onDataChanged(['settings'], () => void load())

watch(staffId, (next, prev) => {
  if (next === prev) return
  proposeOpen.value = false
  approveOpen.value = false
  rejectOpen.value = false
  withdrawOpen.value = false
  disableOpen.value = false
  proposals.value = []
  pendingOpen.value = {}
  loadError.value = ''
  loaded.value = false
  if (next) void load()
})

function metaSummary(item: SkillProposal): string {
  const parts = [
    SKILL_SOURCE_LABELS[item.source_kind] ?? item.source_kind,
    item.proposer_name || undefined,
    formatSkillRuns(item.runs),
    formatStamp(item.updated_at)
  ]
  return parts.filter(Boolean).join('，')
}

// 提议新 SOP 建议卡弹窗
const proposing = useModalForm()
const { open: proposeOpen, saving: proposeSaving } = proposing
const proposeFormEl = ref<HTMLElement>()
const proposeErrors = useFieldErrors()
const proposeServerError = ref('')
const draftTitle = ref('')
// 修改已生效的 SOP 时记下原来那条，提交时带上它的标识，批准后替代旧版；新建时为空，标识由系统生成。
const revising = ref<SkillProposal>()
const draftSummary = ref('')
const draftRuns = ref<SkillRun[]>(['chat'])
const draftBody = ref('')
const draftSourceNote = ref('')

const bodyRunes = computed(() => runeLength(draftBody.value.trim()))

function openPropose(item?: SkillProposal) {
  proposing.begin(() => {
    proposeErrors.clear()
    proposeServerError.value = ''
    revising.value = item
    draftTitle.value = item?.title ?? ''
    draftSummary.value = item?.summary ?? ''
    draftRuns.value = item ? SKILL_RUN_OPTIONS.map(o => o.value).filter(run => item.runs.includes(run)) : ['chat']
    draftBody.value = item?.body ?? ''
    draftSourceNote.value = ''
  })
}

function toggleRun(run: SkillRun) {
  proposeErrors.clear('runs')
  proposeServerError.value = ''
  if (draftRuns.value.includes(run)) {
    draftRuns.value = draftRuns.value.filter(r => r !== run)
  } else {
    draftRuns.value = [...draftRuns.value, run]
  }
}

async function submitProposal() {
  proposeServerError.value = ''
  const err = validateSkillDraft({
    title: draftTitle.value,
    summary: draftSummary.value,
    runs: draftRuns.value,
    body: draftBody.value,
    sourceNote: draftSourceNote.value
  })
  if (err) {
    proposeErrors.fail(err.field, err.message, proposeFormEl.value)
    return
  }
  proposeErrors.clear()
  await proposing.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/propose_store_skill', {
      body: {
        slug: revising.value?.slug,
        title: draftTitle.value.trim(),
        summary: draftSummary.value.trim(),
        runs: [...draftRuns.value],
        body: draftBody.value.trim(),
        source_note: draftSourceNote.value.trim() || undefined
      }
    })
    if (!current()) return
    if (!data) {
      proposeServerError.value = errorText(error)
      return
    }
    proposeOpen.value = false
    toast.add({ title: '已提交待老板审批' })
    await load(data.id)
  })
}

// 老板批准生效弹窗
const approving = useModalForm()
const { open: approveOpen, saving: approveSaving } = approving
const approveTarget = ref<SkillProposal>()
const approveReason = ref('')
const approveError = ref('')
const approveReplaces = computed(() => replacedSkill(grouped.value.approved, approveTarget.value))

function askApprove(item: SkillProposal) {
  if (!canReviewProposal(owner.value, item)) return
  approving.begin(() => {
    approveTarget.value = item
    approveReason.value = ''
    approveError.value = ''
  })
}

async function confirmApprove() {
  const item = approveTarget.value
  if (!item || !canReviewProposal(owner.value, item)) return
  const reasonErr = validateReviewReason(approveReason.value, false)
  if (reasonErr) {
    approveError.value = reasonErr
    return
  }
  approveError.value = ''
  await approving.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/approve_store_skill', {
      body: { id: item.id, reason: approveReason.value.trim() || undefined }
    })
    if (!current()) return
    if (!data) {
      approveError.value = errorText(error)
      return
    }
    approveOpen.value = false
    toast.add({ title: '已批准生效' })
    await load()
  })
}

// 老板驳回弹窗
const rejecting = useModalForm()
const { open: rejectOpen, saving: rejectSaving } = rejecting
const rejectTarget = ref<SkillProposal>()
const rejectReason = ref('')
const rejectError = ref('')
const rejectFormEl = ref<HTMLElement>()

function askReject(item: SkillProposal) {
  if (!canReviewProposal(owner.value, item)) return
  rejecting.begin(() => {
    rejectTarget.value = item
    rejectReason.value = ''
    rejectError.value = ''
  })
}

async function confirmReject() {
  const item = rejectTarget.value
  if (!item || !canReviewProposal(owner.value, item)) return
  const reasonErr = validateReviewReason(rejectReason.value, true)
  if (reasonErr) {
    rejectError.value = reasonErr
    void nextTick(() => rejectFormEl.value?.querySelector<HTMLElement>('input, textarea')?.focus())
    return
  }
  rejectError.value = ''
  await rejecting.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/reject_store_skill', {
      body: { id: item.id, reason: rejectReason.value.trim() }
    })
    if (!current()) return
    if (!data) {
      rejectError.value = errorText(error)
      return
    }
    rejectOpen.value = false
    toast.add({ title: '已驳回' })
    await load()
  })
}

// 提议人或老板撤回弹窗
const withdrawing = useModalForm()
const { open: withdrawOpen, saving: withdrawSaving } = withdrawing
const withdrawTarget = ref<SkillProposal>()
const withdrawError = ref('')

function askWithdraw(item: SkillProposal) {
  if (!canWithdrawProposal(owner.value, staffId.value, item)) return
  withdrawing.begin(() => {
    withdrawTarget.value = item
    withdrawError.value = ''
  })
}

async function confirmWithdraw() {
  const item = withdrawTarget.value
  if (!item || !canWithdrawProposal(owner.value, staffId.value, item)) return
  withdrawError.value = ''
  await withdrawing.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/withdraw_store_skill', {
      body: { id: item.id }
    })
    if (!current()) return
    if (!data) {
      withdrawError.value = errorText(error)
      return
    }
    withdrawOpen.value = false
    toast.add({ title: '已撤回' })
    await load()
  })
}

// 老板停用已生效 SOP 弹窗
const disabling = useModalForm()
const { open: disableOpen, saving: disableSaving } = disabling
const disableTarget = ref<SkillProposal>()
const disableError = ref('')

function askDisable(item: SkillProposal) {
  if (!canDisableProposal(owner.value, item)) return
  disabling.begin(() => {
    disableTarget.value = item
    disableError.value = ''
  })
}

async function confirmDisable() {
  const item = disableTarget.value
  if (!item || !canDisableProposal(owner.value, item)) return
  disableError.value = ''
  await disabling.save(async (current) => {
    const { data, error } = await api.POST('/api/ops/disable_store_skill', {
      body: { id: item.id }
    })
    if (!current()) return
    if (!data) {
      disableError.value = errorText(error)
      return
    }
    disableOpen.value = false
    toast.add({ title: '已停用' })
    await load()
  })
}
</script>

<template>
  <div>
    <SettingsHead title="门店 SOP">
      <UButton data-testid="skill-propose-open" @click="openPropose()">提议新 SOP</UButton>
    </SettingsHead>

    <ListSkeleton v-if="!loaded && !loadError" />
    <LoadError v-else-if="!loaded" title="门店 SOP 加载失败" :hint="loadError" @retry="load()" />

    <div v-else class="space-y-12">
      <!-- 第一层：待老板审批 -->
      <section data-testid="skills-pending">
        <div class="mb-2 flex min-h-8 items-center gap-2">
          <span v-if="owner && grouped.pending.length" class="size-1.5 shrink-0 rounded-full bg-ink-red" aria-hidden="true" />
          <h3 class="text-lead font-semibold">待老板审批</h3>
          <span class="text-meta text-dimmed tabular-nums" data-testid="skills-pending-count">{{ grouped.pending.length }} 条</span>
        </div>
        <EmptyState v-if="!grouped.pending.length" title="暂无待审批的 SOP 建议" />
        <ul v-else>
          <li
            v-for="item in grouped.pending"
            :key="item.id"
            class="group border-b border-line py-3"
            :data-skill-proposal="item.id"
            data-skill-status="pending"
          >
            <details :open="!!pendingOpen[item.id]" @toggle="onPendingToggle(item.id, $event)">
              <summary class="flex cursor-pointer items-center gap-x-2 text-base">
                <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed transition-transform group-has-[details[open]]:rotate-90" aria-hidden="true" />
                <span class="min-w-0 flex-1 truncate font-medium" :title="item.title">{{ item.title }}</span>
                <span class="shrink-0 text-meta text-dimmed tabular-nums">{{ metaSummary(item) }}</span>
              </summary>
              <div class="mt-2 space-y-2 ps-6">
                <p class="text-sm text-muted">{{ item.summary }}</p>
                <pre class="whitespace-pre-wrap break-words font-sans text-sm text-pretty" data-testid="skill-body">{{ item.body }}</pre>
                <p v-if="replacedSkill(grouped.approved, item)" class="text-meta text-muted" data-testid="skill-replaces">修改已生效的「{{ replacedSkill(grouped.approved, item)?.title }}」，批准后替代它</p>
                <p v-if="item.source_note" class="text-meta text-dimmed">来源：{{ item.source_note }}</p>
                <div class="flex flex-wrap items-center gap-2 pt-1">
                  <template v-if="canReviewProposal(owner, item)">
                    <UButton size="sm" color="neutral" variant="ghost" data-testid="skill-approve-btn" @click="askApprove(item)">批准生效</UButton>
                    <UButton size="sm" color="neutral" variant="ghost" data-testid="skill-reject-btn" @click="askReject(item)">驳回</UButton>
                  </template>
                  <span v-else class="text-meta text-muted" data-testid="skill-pending-hint">待老板审批后生效</span>
                  <UButton
                    v-if="canWithdrawProposal(owner, staffId, item)"
                    size="sm"
                    color="neutral"
                    variant="ghost"
                    data-testid="skill-withdraw-btn"
                    @click="askWithdraw(item)"
                  >
                    撤回
                  </UButton>
                </div>
              </div>
            </details>
          </li>
        </ul>
      </section>

      <!-- 第二层：已生效 SOP -->
      <section data-testid="skills-approved">
        <div class="mb-2 flex min-h-8 items-center gap-2">
          <h3 class="text-lead font-semibold">已生效 SOP</h3>
          <span class="text-meta text-dimmed tabular-nums" data-testid="skills-approved-count">{{ grouped.approved.length }} / {{ SKILL_LIMITS.maxApproved }}</span>
        </div>
        <EmptyState v-if="!grouped.approved.length" title="暂无已生效的门店 SOP" />
        <ul v-else>
          <li
            v-for="item in allApproved ? grouped.approved : grouped.approved.slice(0, SHORT)"
            :key="item.id"
            class="group border-b border-line py-3"
            :data-skill-proposal="item.id"
            data-skill-status="approved"
          >
            <details>
              <summary class="flex cursor-pointer items-center gap-x-2 text-base">
                <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed transition-transform group-has-[details[open]]:rotate-90" aria-hidden="true" />
                <span class="min-w-0 flex-1 truncate font-medium" :title="item.title">{{ item.title }}</span>
                <span class="shrink-0 text-meta text-dimmed tabular-nums">{{ formatSkillRuns(item.runs) }}，{{ item.reviewed_at ? formatStamp(item.reviewed_at) : formatStamp(item.updated_at) }}</span>
              </summary>
              <div class="mt-2 space-y-2 ps-6">
                <p class="text-sm text-muted">{{ item.summary }}</p>
                <pre class="whitespace-pre-wrap break-words font-sans text-sm text-pretty" data-testid="skill-body">{{ item.body }}</pre>
                <p class="text-meta text-dimmed">
                  {{ SKILL_SOURCE_LABELS[item.source_kind] ?? item.source_kind }}<template v-if="item.proposer_name">，提议人 {{ item.proposer_name }}</template><template v-if="item.reviewer_name">，批准人 {{ item.reviewer_name }}</template><template v-if="item.review_reason">，备注：{{ item.review_reason }}</template>
                </p>
                <div class="flex flex-wrap items-center gap-2 pt-1">
                  <UButton size="sm" color="neutral" variant="ghost" data-testid="skill-revise-btn" @click="openPropose(item)">提议修改</UButton>
                  <UButton v-if="canDisableProposal(owner, item)" size="sm" color="neutral" variant="ghost" data-testid="skill-disable-btn" @click="askDisable(item)">停用</UButton>
                </div>
              </div>
            </details>
          </li>
        </ul>
        <ShowAll v-model="allApproved" :total="grouped.approved.length" :short="SHORT" unit="条" />
      </section>

      <!-- 第三层：不再生效的历史记录 -->
      <section data-testid="skills-archived">
        <details class="group" :open="archivedOpen" @toggle="archivedOpen = ($event.target as HTMLDetailsElement).open">
          <summary class="flex min-h-8 cursor-pointer list-none items-center gap-2 [&::-webkit-details-marker]:hidden" data-testid="skills-archived-toggle">
            <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-muted transition-transform" :class="archivedOpen && 'rotate-90'" aria-hidden="true" />
            <h3 class="text-lead font-semibold">历史记录</h3>
            <span class="text-meta text-dimmed tabular-nums" data-testid="skills-archived-count">{{ grouped.archived.length }} 条</span>
          </summary>
          <div class="mt-2">
            <EmptyState v-if="!grouped.archived.length" title="暂无历史记录" />
            <ul v-else>
              <li
                v-for="item in allArchived ? grouped.archived : grouped.archived.slice(0, SHORT)"
                :key="item.id"
                class="group/row border-b border-line py-3"
                :data-skill-proposal="item.id"
                :data-skill-status="item.status"
              >
                <details>
                  <summary class="flex cursor-pointer items-center gap-x-2 text-base">
                    <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed transition-transform group-has-[details[open]]/row:rotate-90" aria-hidden="true" />
                    <span class="min-w-0 flex-1 truncate font-medium" :title="item.title">{{ item.title }}</span>
                    <span class="shrink-0 text-meta text-dimmed tabular-nums">{{ SKILL_STATUS_LABELS[item.status] }}，{{ formatStamp(item.updated_at) }}</span>
                  </summary>
                  <div class="mt-2 space-y-2 ps-6">
                    <p class="text-sm text-muted">{{ item.summary }}</p>
                    <pre class="whitespace-pre-wrap break-words font-sans text-sm text-pretty">{{ item.body }}</pre>
                    <p v-if="item.review_reason" class="text-meta text-muted" data-testid="skill-review-reason">审批说明：{{ item.review_reason }}</p>
                  </div>
                </details>
              </li>
            </ul>
            <ShowAll v-model="allArchived" :total="grouped.archived.length" :short="SHORT" unit="条" />
          </div>
        </details>
      </section>
    </div>

    <!-- 提议新 SOP 弹窗 -->
    <FormModal
      v-model:open="proposeOpen"
      :title="revising ? `修改「${revising.title}」` : '提议新 SOP'"
      :description="`${revising ? '老板批准后替代现在这一版，批准前仍按现在这一版执行' : '提交后须经老板批准才生效'}；所有字段严禁填写顾客姓名、别名或手机号。`"
      body-class="space-y-4"
      submit-label="提交审批"
      submit-testid="skill-propose-submit"
      :loading="proposeSaving"
      @submit="submitProposal"
    >
      <div ref="proposeFormEl" class="space-y-4">
        <UFormField label="标题" :error="proposeErrors.errors.title" data-field="title">
          <UInput
            v-model="draftTitle"
            class="w-full"
            placeholder="例如 烫发售后回访标准"
            data-testid="skill-input-title"
            @update:model-value="proposeErrors.clear('title'); proposeServerError = ''"
          />
        </UFormField>

        <UFormField label="一句话用途" :error="proposeErrors.errors.summary" help="批准后显示在 AI 技能目录里，不超过 120 字" data-field="summary">
          <UInput
            v-model="draftSummary"
            class="w-full"
            placeholder="例如 烫发离店后三天回访与返修接待流程"
            data-testid="skill-input-summary"
            @update:model-value="proposeErrors.clear('summary'); proposeServerError = ''"
          />
        </UFormField>

        <UFormField label="适用运行范围" :error="proposeErrors.errors.runs" data-field="runs">
          <div class="flex flex-wrap gap-2" role="group" aria-label="适用运行范围">
            <button
              v-for="opt in SKILL_RUN_OPTIONS"
              :key="opt.value"
              type="button"
              class="min-h-8 rounded-full px-3 text-sm transition-colors"
              :class="draftRuns.includes(opt.value) ? 'bg-picked font-medium text-picked-text' : 'bg-fill text-muted hover:bg-fill-hover hover:text-default'"
              :aria-pressed="draftRuns.includes(opt.value)"
              :data-testid="`skill-run-${opt.value}`"
              @click="toggleRun(opt.value)"
            >
              {{ opt.label }}
            </button>
          </div>
        </UFormField>

        <UFormField label="SOP 正文" :error="proposeErrors.errors.body" :help="`请写通用门店做法，严禁填写顾客姓名、别名、手机号或尾号（${bodyRunes}/${SKILL_LIMITS.body} 字）`" data-field="body">
          <UTextarea
            v-model="draftBody"
            :rows="6"
            autoresize
            class="w-full"
            placeholder="分条写出本店统一执行步骤"
            data-testid="skill-input-body"
            @update:model-value="proposeErrors.clear('body'); proposeServerError = ''"
          />
        </UFormField>

        <UFormField label="来源说明（选填）" :error="proposeErrors.errors.sourceNote" help="例如晨会复盘、近期客诉总结，不含顾客隐私" data-field="sourceNote">
          <UInput
            v-model="draftSourceNote"
            class="w-full"
            placeholder="选填，最多 200 字"
            data-testid="skill-input-source-note"
            @update:model-value="proposeErrors.clear('sourceNote'); proposeServerError = ''"
          />
        </UFormField>

        <p v-if="proposeServerError" class="text-sm text-error" role="alert" data-testid="skill-propose-error">{{ proposeServerError }}</p>
      </div>
    </FormModal>

    <!-- 老板批准确认弹窗 -->
    <FormModal
      v-model:open="approveOpen"
      :title="`批准「${approveTarget?.title ?? ''}」生效？`"
      :description="approveReplaces ? `批准后 AI 立即按它执行，替代现在生效的「${approveReplaces.title}」。` : '批准后 AI 立即按它执行。'"
      body-class="space-y-4"
      submit-label="批准生效"
      submit-testid="skill-approve-confirm"
      :loading="approveSaving"
      @submit="confirmApprove"
    >
      <UFormField label="审批备注（选填）" :error="approveError">
        <UInput v-model="approveReason" class="w-full" placeholder="选填，最多 200 字" data-testid="skill-approve-reason" @update:model-value="approveError = ''" />
      </UFormField>
    </FormModal>

    <!-- 老板驳回确认弹窗 -->
    <FormModal
      v-model:open="rejectOpen"
      :title="`驳回「${rejectTarget?.title ?? ''}」？`"
      description="驳回后该建议卡永不生效，留存在历史记录中。"
      body-class="space-y-4"
      submit-label="确认驳回"
      submit-color="error"
      submit-testid="skill-reject-confirm"
      :loading="rejectSaving"
      @submit="confirmReject"
    >
      <div ref="rejectFormEl">
        <UFormField label="驳回理由" :error="rejectError">
          <UInput v-model="rejectReason" class="w-full" placeholder="请说明驳回原因，最多 200 字" data-testid="skill-reject-reason" @update:model-value="rejectError = ''" />
        </UFormField>
      </div>
    </FormModal>

    <!-- 撤回确认弹窗 -->
    <FormModal
      v-model:open="withdrawOpen"
      :title="`撤回「${withdrawTarget?.title ?? ''}」？`"
      description="撤回后该建议卡不再待审批，永不生效。"
      body-class="space-y-3"
      submit-label="确认撤回"
      submit-color="error"
      submit-testid="skill-withdraw-confirm"
      :loading="withdrawSaving"
      :has-body="!!withdrawError"
      @submit="confirmWithdraw"
    >
      <p v-if="withdrawError" class="text-sm text-error" role="alert">{{ withdrawError }}</p>
    </FormModal>

    <!-- 停用确认弹窗 -->
    <FormModal
      v-model:open="disableOpen"
      :title="`停用「${disableTarget?.title ?? ''}」？`"
      description="停用后 AI 不再按它执行，内容留在历史记录里；要恢复需重新提议并批准。"
      body-class="space-y-3"
      submit-label="停用"
      submit-color="error"
      submit-testid="skill-disable-confirm"
      :loading="disableSaving"
      :has-body="!!disableError"
      @submit="confirmDisable"
    >
      <p v-if="disableError" class="text-sm text-error" role="alert">{{ disableError }}</p>
    </FormModal>
  </div>
</template>
