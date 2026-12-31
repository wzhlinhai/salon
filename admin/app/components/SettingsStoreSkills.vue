<script setup lang="ts">
import {
  canDisableProposal,
  canReviewProposal,
  canWithdrawProposal,
  groupSkillProposals,
  replacedSkill,
  proposalMeta,
  runeLength,
  SKILL_LIMITS,
  SKILL_STATUS_LABELS,
  validateRejectReason,
  validateSkillDraft,
  withBackground,
  worksInBackground,
  type SkillProposal
} from '~/utils/storeSkills'

// 门店流程建议：全员可看、可提议新流程或提议修改已生效的、可撤回本人待审建议；只有老板可批准、驳回和停用。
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
// 一次只展开一条，和今天页的待处理一样就地展开。
const opened = ref('')

function toggle(item: SkillProposal) {
  opened.value = opened.value === item.id ? '' : item.id
}

async function load() {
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
  loadError.value = ''
  loaded.value = true
}

onMounted(() => void load())
onDataChanged(['settings'], () => void load())

watch(staffId, (next, prev) => {
  if (next === prev) return
  proposeOpen.value = false
  rejectOpen.value = false
  withdrawOpen.value = false
  disableOpen.value = false
  proposals.value = []
  opened.value = ''
  rowError.value = undefined
  loadError.value = ''
  loaded.value = false
  if (next) void load()
})

// 新建或修改。老板自己写的不用再审一遍，提交后直接生效；员工写的等老板批准。
const proposing = useModalForm()
const { open: proposeOpen, saving: proposeSaving } = proposing
const proposeFormEl = ref<HTMLElement>()
const proposeErrors = useFieldErrors()
const proposeServerError = ref('')
const draftTitle = ref('')
// 修改已生效的流程时记下原来那条，提交时带上它的标识，批准后替代旧版；新建时为空，标识由系统生成。
const revising = ref<SkillProposal>()
const draftSummary = ref('')
const draftBody = ref('')
const draftBackground = ref(false)

// 快写满时才显示字数。
const bodyLeft = computed(() => SKILL_LIMITS.body - runeLength(draftBody.value.trim()))

function openPropose(item?: SkillProposal) {
  proposing.begin(() => {
    proposeErrors.clear()
    proposeServerError.value = ''
    revising.value = item
    draftTitle.value = item?.title ?? ''
    draftSummary.value = item?.summary ?? ''
    draftBackground.value = !!item && worksInBackground(item.runs)
    draftBody.value = item?.body ?? ''
  })
}

async function submitProposal() {
  proposeServerError.value = ''
  const err = validateSkillDraft({
    title: draftTitle.value,
    summary: draftSummary.value,
    body: draftBody.value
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
        runs: withBackground(revising.value?.runs, draftBackground.value),
        body: draftBody.value.trim()
      }
    })
    if (!current()) return
    if (!data) {
      proposeServerError.value = errorText(error)
      return
    }
    if (owner.value) {
      const approved = await api.POST('/api/ops/approve_store_skill', { body: { id: data.id } })
      if (!current()) return
      proposeOpen.value = false
      if (approved.data) toast.add({ title: '已生效' })
      else rowError.value = { id: data.id, message: errorText(approved.error) }
      opened.value = approved.data ? '' : data.id
    } else {
      proposeOpen.value = false
      toast.add({ title: '已提交，等老板批准' })
    }
    await load()
  })
}

// 内容就在展开的那一行里，批准不再弹窗；批错了可以停用。没批成的原因写在这一行。
const approvingId = ref('')
const rowError = ref<{ id: string, message: string }>()

async function approve(item: SkillProposal) {
  if (approvingId.value || !canReviewProposal(owner.value, item)) return
  approvingId.value = item.id
  rowError.value = undefined
  const { data, error } = await api.POST('/api/ops/approve_store_skill', { body: { id: item.id } })
  approvingId.value = ''
  if (!data) {
    rowError.value = { id: item.id, message: errorText(error) }
    return
  }
  opened.value = ''
  toast.add({ title: '已批准' })
  await load()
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
  const reasonErr = validateRejectReason(rejectReason.value)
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
    opened.value = ''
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
    opened.value = ''
    toast.add({ title: '已撤回' })
    await load()
  })
}

// 老板停用已生效流程弹窗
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
    opened.value = ''
    toast.add({ title: '已停用' })
    await load()
  })
}
</script>

<template>
  <div>
    <SettingsHead title="门店流程">
      <PrimaryAction><UButton data-testid="skill-propose-open" @click="openPropose()">新建流程</UButton></PrimaryAction>
    </SettingsHead>

    <ListSkeleton v-if="!loaded && !loadError" />
    <LoadError v-else-if="!loaded" title="门店流程加载失败" :hint="loadError" @retry="load()" />

    <div v-else class="space-y-12">
      <section v-if="grouped.pending.length" data-testid="skills-pending">
        <h3 class="text-lead font-semibold">待批准</h3>
        <ul class="row-list mt-1 [--row-inset:12px]">
          <SkillRow
            v-for="item in grouped.pending"
            :key="item.id"
            :item="item"
            :open="opened === item.id"
            :meta="proposalMeta(item)"
            @toggle="toggle(item)"
          >
            <p v-if="replacedSkill(grouped.approved, item)" class="text-meta text-muted" data-testid="skill-replaces">批准后替代现在的「{{ replacedSkill(grouped.approved, item)?.title }}」</p>
            <p v-if="rowError?.id === item.id" class="text-sm text-error" role="alert" data-testid="skill-row-error">{{ rowError.message }}</p>
            <template #actions>
              <template v-if="canReviewProposal(owner, item)">
                <UButton size="sm" color="neutral" variant="ghost" class="bg-page" data-testid="skill-approve-btn" :loading="approvingId === item.id" @click="approve(item)">批准</UButton>
                <UButton size="sm" color="neutral" variant="ghost" class="bg-page" data-testid="skill-reject-btn" @click="askReject(item)">驳回</UButton>
              </template>
              <UButton v-else-if="canWithdrawProposal(owner, staffId, item)" size="sm" color="neutral" variant="ghost" class="bg-page" data-testid="skill-withdraw-btn" @click="askWithdraw(item)">撤回</UButton>
            </template>
          </SkillRow>
        </ul>
      </section>

      <section data-testid="skills-approved">
        <h3 v-if="grouped.pending.length" class="text-lead font-semibold">使用中</h3>
        <EmptyState v-if="!grouped.approved.length" title="暂无使用中的流程" />
        <ul v-else class="row-list [--row-inset:12px]" :class="grouped.pending.length ? 'mt-1' : ''">
          <SkillRow
            v-for="item in allApproved ? grouped.approved : grouped.approved.slice(0, SHORT)"
            :key="item.id"
            :item="item"
            :open="opened === item.id"
            @toggle="toggle(item)"
          >
            <template #actions>
              <UButton size="sm" color="neutral" variant="ghost" class="bg-page" data-testid="skill-revise-btn" @click="openPropose(item)">修改</UButton>
              <UButton v-if="canDisableProposal(owner, item)" size="sm" color="neutral" variant="ghost" class="bg-page" data-testid="skill-disable-btn" @click="askDisable(item)">停用</UButton>
            </template>
          </SkillRow>
        </ul>
        <ShowAll v-model="allApproved" :total="grouped.approved.length" :short="SHORT" unit="条" />
      </section>

      <section v-if="grouped.archived.length" data-testid="skills-archived">
        <button type="button" class="unfold" :aria-expanded="archivedOpen" data-testid="skills-archived-toggle" @click="archivedOpen = !archivedOpen">{{ archivedOpen ? '收起历史' : `历史 ${grouped.archived.length} 条` }}</button>
        <FoldBox>
          <div v-if="archivedOpen">
            <ul class="row-list mt-1 [--row-inset:12px]">
              <SkillRow
                v-for="item in allArchived ? grouped.archived : grouped.archived.slice(0, SHORT)"
                :key="item.id"
                :item="item"
                :open="opened === item.id"
                :meta="`${SKILL_STATUS_LABELS[item.status]}，${formatStamp(item.updated_at)}`"
                @toggle="toggle(item)"
              >
                <p v-if="item.status === 'rejected' && item.review_reason" class="text-meta text-muted" data-testid="skill-review-reason">驳回理由：{{ item.review_reason }}</p>
              </SkillRow>
            </ul>
            <ShowAll v-model="allArchived" :total="grouped.archived.length" :short="SHORT" unit="条" />
          </div>
        </FoldBox>
      </section>
    </div>

    <FormModal
      v-model:open="proposeOpen"
      :title="revising ? '修改流程' : '新建流程'"
      :ui="{ content: 'sm:max-w-[560px]' }"
      :submit-label="owner ? (revising ? '保存' : '新建') : '提交'"
      submit-testid="skill-propose-submit"
      :loading="proposeSaving"
      @submit="submitProposal"
    >
      <div ref="proposeFormEl" class="space-y-5">
        <UFormField label="名称" :error="proposeErrors.errors.title" data-field="title">
          <UInput v-model="draftTitle" class="w-full" data-testid="skill-input-title" @update:model-value="proposeErrors.clear('title'); proposeServerError = ''" />
        </UFormField>
        <UFormField label="什么时候用" :error="proposeErrors.errors.summary" data-field="summary">
          <UInput v-model="draftSummary" class="w-full" placeholder="例如：烫发离店后第三天" data-testid="skill-input-summary" @update:model-value="proposeErrors.clear('summary'); proposeServerError = ''" />
        </UFormField>
        <UFormField label="步骤" :error="proposeErrors.errors.body" :help="bodyLeft < 100 ? (bodyLeft < 0 ? `超出 ${-bodyLeft} 字` : `还能写 ${bodyLeft} 字`) : '不写顾客姓名和手机号'" data-field="body">
          <UTextarea v-model="draftBody" :rows="8" autoresize class="w-full" data-testid="skill-input-body" @update:model-value="proposeErrors.clear('body'); proposeServerError = ''" />
        </UFormField>
        <USwitch v-model="draftBackground" label="AI 自动办事时也照做" data-testid="skill-background" />
        <p v-if="proposeServerError" class="text-sm text-error" role="alert" data-testid="skill-propose-error">{{ proposeServerError }}</p>
      </div>
    </FormModal>

    <FormModal
      v-model:open="rejectOpen"
      :title="`驳回「${rejectTarget?.title ?? ''}」？`"
      submit-label="驳回"
      submit-color="error"
      submit-testid="skill-reject-confirm"
      :loading="rejectSaving"
      @submit="confirmReject"
    >
      <div ref="rejectFormEl">
        <UFormField label="理由" :error="rejectError">
          <UInput v-model="rejectReason" class="w-full" data-testid="skill-reject-reason" @update:model-value="rejectError = ''" />
        </UFormField>
      </div>
    </FormModal>

    <FormModal
      v-model:open="withdrawOpen"
      :title="`撤回「${withdrawTarget?.title ?? ''}」？`"
      submit-label="撤回"
      submit-color="error"
      submit-testid="skill-withdraw-confirm"
      :loading="withdrawSaving"
      :has-body="!!withdrawError"
      @submit="confirmWithdraw"
    >
      <p class="text-sm text-error" role="alert">{{ withdrawError }}</p>
    </FormModal>

    <FormModal
      v-model:open="disableOpen"
      :title="`停用「${disableTarget?.title ?? ''}」？`"
      description="停用后 AI 不再照做，要恢复需重新新建。"
      submit-label="停用"
      submit-color="error"
      submit-testid="skill-disable-confirm"
      :loading="disableSaving"
      :has-body="!!disableError"
      @submit="confirmDisable"
    >
      <p class="text-sm text-error" role="alert">{{ disableError }}</p>
    </FormModal>
  </div>
</template>
