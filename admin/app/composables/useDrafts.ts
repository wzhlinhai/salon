import type { components } from '~/utils/api'

export type Draft = components['schemas']['Draft']
export type DraftView = components['schemas']['DraftView']

// AI 草稿收件箱：侧栏计数、待处理页和 AI 对话面板共用一份列表，任一处确认或拒绝后各处同时更新。
// 列表只拉待确认的（工单 #251：已处理的越积越多，每分钟全拉一遍太重）；已处理的在待处理页底下分页看。
// 上次还在待确认、这次不在了的草稿（这里或别人刚处理掉的），补取一页最新的已处理草稿记进 settled，
// 开着的卡片（对话里、详情里）才能看到它已确认或已拒绝，而不是停在旧的「待确认」。
// 列表按员工记，换人登录后不会显示上一个人的草稿；员工名用于显示草稿的发起人。
// settled 只留最近这么多张，开一整天也不会越积越多；更早的卡片退回传进来的那一份。
const SETTLED_KEPT = 50

interface DraftState {
  staffId: string
  pending: Draft[]
  settled: Draft[]
  // 已离开待确认、但还没补到最新状态的草稿；补取失败时留到下次刷新。
  unresolved: string[]
}

export function useDrafts() {
  const api = useApi()
  const toast = useToast()
  const { me } = useMe()
  const state = useState<DraftState | null>('drafts-list', () => null)
  const names = useState<Record<string, string>>('drafts-staff-names', () => ({}))
  // 每次加载取一个新号，返回时号码已变说明有更新的请求或换了人，丢弃结果。
  const generation = useState<number>('drafts-generation', () => 0)

  const drafts = computed(() => {
    const staffId = me.value?.staff.id
    return staffId && state.value?.staffId === staffId ? [...state.value.pending, ...state.value.settled] : []
  })
  const pending = computed(() => drafts.value.filter(draft => draft.status === 'pending'))
  // 本人的列表一次都没读到过时读失败：待处理页原地给「重试」，别写成「没有未处理的草稿」让人以为收件箱空了。
  const loaded = computed(() => !!me.value && state.value?.staffId === me.value.staff.id)
  const loadError = useState<string>('drafts-error', () => '')

  // quiet：后台定时刷新失败时不弹提示，免得断网时每分钟弹一次。
  async function load(options: { quiet?: boolean } = {}) {
    const staffId = me.value?.staff.id
    if (!staffId) return
    const current = ++generation.value
    const [list, staff] = await Promise.all([
      api.POST('/api/ops/list_drafts', { body: { status: 'pending' } }),
      api.POST('/api/ops/list_staff_options', { body: {} })
    ])
    if (current !== generation.value || me.value?.staff.id !== staffId) return
    if (staff.data) names.value = Object.fromEntries(staff.data.staff.map(row => [row.id, row.name]))
    if (!list.data) {
      if (!loaded.value) loadError.value = errorText(list.error)
      else if (!options.quiet) toast.add({ title: errorText(list.error), color: 'error' })
      return
    }
    const before = state.value?.staffId === staffId ? state.value : null
    const now = new Set(list.data.drafts.map(draft => draft.id))
    const gone = new Set([
      ...(before?.unresolved ?? []),
      ...(before?.pending ?? []).map(draft => draft.id)
    ].filter(id => !now.has(id)))
    let settled = (before?.settled ?? []).filter(draft => !now.has(draft.id))
    let unresolved: string[] = []
    if (gone.size) {
      // 刚处理掉的草稿在已处理的第一页里；第一页里找不到的更早，不再追。
      // 请求失败时记下这些 ID，下次刷新再补，卡片先停在旧状态。
      const decided = await api.POST('/api/ops/list_drafts', { body: { status: 'decided' } })
      if (current !== generation.value || me.value?.staff.id !== staffId) return
      if (decided.data) {
        const fresh = decided.data.drafts.filter(draft => gone.has(draft.id))
        const freshIds = new Set(fresh.map(draft => draft.id))
        settled = [...fresh, ...settled.filter(draft => !freshIds.has(draft.id))].slice(0, SETTLED_KEPT)
      } else {
        unresolved = [...gone]
      }
    }
    loadError.value = ''
    state.value = { staffId, pending: list.data.drafts, settled, unresolved }
  }

  // 换人登录时丢掉上一个人的列表和进行中的请求。
  function reset() {
    generation.value++
    state.value = null
    loadError.value = ''
  }

  function staffName(id: string | null | undefined) {
    if (!id) return ''
    return names.value[id] ?? '已删除员工'
  }

  return { drafts, pending, loaded, loadError, load, reset, staffName }
}
