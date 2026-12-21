import { createDraftDecision } from '~/utils/draftDecision'

// 草稿决定（确认、拒绝）及全部后续动作，见 utils/draftDecision.ts。
// 统一防重复点击和换人登录后的迟到结果；DraftCard 与 HomeInbox 共用这一处实现。
export function useDraftDecision() {
  const api = useApi()
  const toast = useToast()
  const { me } = useMe()
  const { load: loadDrafts } = useDrafts()
  const { refresh: refreshChat } = useAiChat()

  return createDraftDecision({
    staffId: () => me.value?.staff.id,
    confirmDraft: (id, version) => api.POST('/api/ops/confirm_draft', { body: { id, version } }),
    rejectDraft: (id, reason) => api.POST('/api/ops/reject_draft', { body: { id, reason } }),
    describeError: errorText,
    toast: (title, color) => toast.add({ title, color }),
    notifyDataChanged,
    refreshChat,
    loadDrafts
  })
}
