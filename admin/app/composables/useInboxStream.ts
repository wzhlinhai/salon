import { reminderSubjectLink, reminderUnread } from '~/utils/inbox'
import { followInboxStream, inboxReconnectDelay, type InboxStreamEvent } from '~/utils/inboxStream'

// 新派发的紧急提醒（tier=now）提示条内容：只为实时推送到的立即提醒出现，安静不打断，带一键跳转。
export interface UrgentInboxNotice {
  id: string
  body: string
  // to 换页；conversation 在 AI 面板里打开那个对话（定时任务的结果），两个只有一个。
  to?: string
  conversation?: string
  actionLabel: string
}

// 员工待处理收件箱实时推送：已登录且标签页可见时连接 GET /api/ai/inbox/stream，
// 收到事件后立即刷新草稿和提醒（<1s），断线后按指数退避重连，60s 轮询继续兜底。
export function useInboxStream() {
  const { me, can } = useMe()
  const { load: loadDrafts } = useDrafts()
  const { items: reminders, load: loadReminders } = useMyReminders()
  const config = useRuntimeConfig()

  const urgentNotice = useState<UrgentInboxNotice | null>('inbox-urgent-notice', () => null)
  const seenUrgent = new Set<string>()

  let abortController: AbortController | null = null
  let reconnectTimer: ReturnType<typeof setTimeout> | undefined
  let attempt = 0
  let active = false

  function clearReconnect() {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer)
      reconnectTimer = undefined
    }
  }

  function disconnect() {
    clearReconnect()
    abortController?.abort()
    abortController = null
  }

  function dismissNotice() {
    urgentNotice.value = null
  }

  async function handleEvent(ev: InboxStreamEvent) {
    const staffId = me.value?.staff.id
    if (!staffId) return
    if (ev.kind === 'draft_created') {
      await loadDrafts({ quiet: true })
      return
    }
    if (ev.kind === 'inbox_changed') {
      await Promise.all([loadDrafts({ quiet: true }), loadReminders({ quiet: true })])
      return
    }
    if (ev.kind === 'urgent_reminder') {
      await Promise.all([loadReminders({ quiet: true }), loadDrafts({ quiet: true })])
      if (me.value?.staff.id !== staffId) return
      if (ev.tier && ev.tier !== 'now') return
      const target = ev.reminder_id
        ? reminders.value.find(item => item.id === ev.reminder_id || item.replies.some(reply => reply.id === ev.reminder_id))
        : reminders.value.find(item => item.tier === 'now' && reminderUnread(item) && !seenUrgent.has((item.replies.at(-1) ?? item).id))
      if (!target) return
      // 同一件事的后续（定时任务第二天的结果等）接在原来那条下面，按最新那句认，不漏提示。
      const latest = target.replies.at(-1) ?? target
      if (seenUrgent.has(latest.id)) return
      seenUrgent.add(latest.id)
      const link = reminderSubjectLink(target, can)
      urgentNotice.value = {
        id: target.id,
        body: latest.body,
        to: link?.conversation ? undefined : link?.to ?? '/#inbox',
        conversation: link?.conversation,
        actionLabel: link?.label ?? '查看'
      }
    }
  }

  function shouldConnect() {
    return active && !!me.value?.staff.id && typeof document !== 'undefined' && document.visibilityState === 'visible'
  }

  async function connect() {
    disconnect()
    if (!shouldConnect()) return
    const token = getToken()
    if (!token) return
    const controller = new AbortController()
    abortController = controller
    const url = `${config.public.apiBase}/api/ai/inbox/stream`
    const result = await followInboxStream(url, token, controller.signal, (ev) => {
      attempt = 0
      void handleEvent(ev)
    })
    if (abortController === controller) abortController = null
    if (controller.signal.aborted || !shouldConnect() || result === 'unauthorized') return
    const delay = inboxReconnectDelay(attempt++)
    clearReconnect()
    reconnectTimer = setTimeout(() => {
      void connect()
    }, delay)
  }

  function onVisibilityChange() {
    if (document.visibilityState === 'visible') {
      attempt = 0
      void connect()
    } else {
      disconnect()
    }
  }

  function start() {
    if (active) return
    active = true
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVisibilityChange)
    }
    void connect()
  }

  function stop() {
    active = false
    disconnect()
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
  }

  watch(() => me.value?.staff.id, (staffId) => {
    seenUrgent.clear()
    urgentNotice.value = null
    attempt = 0
    if (staffId && active) void connect()
    else disconnect()
  })

  return { urgentNotice, dismissNotice, start, stop }
}
