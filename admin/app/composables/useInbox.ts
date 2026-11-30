import { groupInbox } from '~/utils/inbox'

// 待处理：草稿和我的提醒两份列表各自加载、各自刷新，这里只把它们排成四组（规则在 utils/inbox.ts）。
export function useInbox() {
  const { me } = useMe()
  const { drafts, loaded: draftsLoaded, loadError: draftsError, load: loadDrafts } = useDrafts()
  const { items, loaded: remindersLoaded, loadError: remindersError, load: loadReminders } = useMyReminders()

  const groups = computed(() => groupInbox(drafts.value, items.value, me.value?.staff.id))
  const loaded = computed(() => draftsLoaded.value && remindersLoaded.value)
  const loadError = computed(() => draftsError.value || remindersError.value)

  function load() {
    return Promise.all([loadDrafts(), loadReminders()])
  }

  return { groups, loaded, loadError, load }
}
