import type { ItemKind } from '~/utils/colorDay'
import type { components } from '~/utils/api'

type ItemColor = components['schemas']['ItemColor']

// 每个项目是哪一类（色块的颜色和外形）：店里选过的照选的，没选过的由后端按类别和名字推断。
// 外壳（app.vue）登录后读一次，全站共用；各处只拿项目 id 来问，不按名字猜。
export function useItemKinds() {
  const api = useApi()
  const list = useState<ItemColor[]>('item-kinds', () => [])
  const kinds = computed<Record<string, ItemKind>>(() => Object.fromEntries(list.value.map(row => [row.item_id, row.color])))
  // 类别和名字都看不出来的，要店里选一次。
  const unsure = computed(() => new Set(list.value.filter(row => !row.sure).map(row => row.item_id)))

  // 读不到就留着上一份，都没有时按剪吹画。
  async function load() {
    const { data } = await api.POST('/api/ops/list_item_colors', { body: {} })
    if (data) list.value = data.items
  }

  function set(items: ItemColor[]) {
    list.value = items
  }

  return { kinds, unsure, load, set }
}
