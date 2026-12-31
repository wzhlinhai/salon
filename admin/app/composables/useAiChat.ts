import { createAiChatSession, createAiChatState, type AiChatState, type StreamSlot } from '~/utils/aiChat'

const EXPANDED_KEY = 'salon-ai-expanded'

// 正在跟的流；换对话、清空时断掉。只在浏览器里用，不放进 useState。
const streamSlot: StreamSlot = { abort: null }

// AI 对话面板：底栏「说一声」和草稿卡片的"修改"都往同一个面板里说话（从底部输入框往上长），不另开页面。
// 会话状态机与调度规则在 utils/aiChat.ts；这里只把状态挂到 useState 并接入真实的 api / 流 / 计时器。
export function useAiChat() {
  const api = useApi()
  const { me } = useMe()
  const { load: loadDrafts } = useDrafts()
  const state = useState<AiChatState>('ai-chat', createAiChatState)

  return createAiChatSession(state, {
    hasUser: () => !!me.value,
    sendMessage: body => api.POST('/api/ops/send_ai_message', { body }),
    getConversation: id => api.POST('/api/ops/get_ai_conversation', { body: { id } }),
    rewindConversation: (id, message_id) => api.POST('/api/ops/rewind_ai_conversation', { body: { id, message_id } }),
    stopConversation: id => api.POST('/api/ops/stop_ai_conversation', { body: { id } }),
    undoAction: id => api.POST('/api/ops/undo_ai_action', { body: { id } }),
    followStream: (id, signal, onEvent) => followStream(`${useRuntimeConfig().public.apiBase}/api/ai/conversations/${id}/stream`, getToken(), signal, onEvent),
    sleep: ms => new Promise(resolve => setTimeout(resolve, ms)),
    setTimeout: (fn, ms) => setTimeout(fn, ms),
    clearTimeout: handle => clearTimeout(handle as ReturnType<typeof setTimeout>),
    describeError: errorText,
    toast: (title, color) => useToast().add({ title, color }),
    notifyDataChanged,
    loadDrafts,
    currentPageContext,
    saveExpanded: value => localStorage.setItem(EXPANDED_KEY, value ? '1' : '0'),
    loadExpanded: () => localStorage.getItem(EXPANDED_KEY) === '1'
  }, streamSlot)
}
