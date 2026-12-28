<script setup lang="ts">
import type { components } from '~/utils/api'

// 团购：平台上的哪张券对应店里哪个项目；下面是商家后台的连接，AI 靠它读平台数据。

type Deal = components['schemas']['Deal']
type Item = components['schemas']['Item']
type Platform = components['schemas']['CreateDealInput']['platform']

const api = useApi()
const toast = useToast()
const deals = ref<Deal[]>([])
const items = ref<Item[]>([])
const itemItems = computed(() => items.value.filter(i => i.active).map(i => ({ label: `${i.name}（${i.price}）`, value: i.id })))

// 一次都没读到过时原地给「重试」，别写成「还没有…」让人以为要重新建；已经有数据（刷新失败）时弹提示就够（usePageLoad）。
const { loading, error: loadError, load } = usePageLoad({
  keep: { name: 'settings-deals', refs: { deals, items } },
  refreshOn: ['catalog'],
  fetch: () => [
    api.POST('/api/ops/list_groupbuy_deals', { body: {} }),
    api.POST('/api/ops/list_items', { body: {} })
  ],
  apply: ([d, i]) => {
    deals.value = d.data!.items
    items.value = i.data!.items
  },
  hasData: () => deals.value.length > 0
})

const { can } = useMe()
const canManage = computed(() => can('settings.manage'))
onMounted(() => {
  if (canManage.value) void load()
})

// 按平台分组。
const groups = computed(() => [...new Set(deals.value.map(d => d.platform))].map(key => ({ title: platformLabel(key), rows: deals.value.filter(d => d.platform === key).sort((a, b) => Number(b.active) - Number(a.active)) })))
const SHORT = 8
const expanded = reactive<Record<string, boolean>>({})

const editor = useModalForm()
const { open, saving } = editor
const editing = ref<Deal | null>(null)
const platform = ref<Platform>('meituan')
const name = ref('')
const purchasePrice = ref('0.00')
const itemID = ref('')
const active = ref(true)

function openEditor(deal: Deal | null) {
  editor.begin(() => {
    editing.value = deal
    platform.value = (deal?.platform as Platform | undefined) ?? 'meituan'
    name.value = deal?.name ?? ''
    purchasePrice.value = deal?.purchase_price ?? '0.00'
    itemID.value = deal?.item_id ?? ''
    active.value = deal?.active ?? true
  })
}

async function save() {
  const body = { name: name.value, purchase_price: purchasePrice.value, item_id: itemID.value }
  const verb = editing.value ? '已更新' : '已新建'
  await editor.post(
    () => editing.value
      ? api.POST('/api/ops/update_groupbuy_deal', { body: { ...body, id: editing.value.id, active: active.value } })
      : api.POST('/api/ops/create_groupbuy_deal', { body: { ...body, platform: platform.value } }),
    async () => {
      open.value = false
      // 刚存的那个可能排在后面，展开这一组让人看得到。
      expanded[platformLabel(platform.value)] = true
      toast.add({ title: `${verb}团购商品「${body.name}」`, color: 'success' })
      await load()
    }
  )
}
</script>

<template>
  <div>
    <SettingsHead title="团购">
      <PrimaryAction v-if="canManage"><UButton @click="openEditor(null)">新建团购商品</UButton></PrimaryAction>
    </SettingsHead>
    <ListView v-if="canManage" :loading="loading" :error="loadError" :empty="!deals.length" :rows="3" error-title="团购商品加载失败" empty-title="暂无团购商品" @retry="load()">
      <div class="space-y-12">
        <section v-for="group in groups" :key="group.title">
          <h3 class="flex min-h-9 items-center gap-2 text-lead font-semibold">{{ group.title }}<span class="text-sm font-normal text-dimmed">{{ group.rows.length }} 个</span></h3>
          <table class="roster lines">
            <thead class="sr-only"><tr><th scope="col">商品</th><th scope="col">对应项目</th><th scope="col">平台购买价</th></tr></thead>
            <tbody>
              <tr v-for="deal in expanded[group.title] ? group.rows : group.rows.slice(0, SHORT)" :key="deal.id" :data-deal="deal.name" class="person" :class="!deal.active && 'text-dimmed'" @click="openEditor(deal)">
                <td><button type="button" class="block text-start font-medium" @click.stop="openEditor(deal)">{{ deal.name }}</button><p v-if="!deal.active">停用</p></td>
                <td>{{ deal.item_name }}</td>
                <td class="text-right font-medium">{{ yuanFixed(deal.purchase_price) }}</td>
              </tr>
            </tbody>
          </table>
          <ShowAll v-model="expanded[group.title]" :total="group.rows.length" :short="SHORT" unit="个" />
        </section>
      </div>
    </ListView>
    <PlatformConnections v-if="can('platform.browse')" :class="canManage && 'mt-12'" />

    <FormModal v-model:open="open" :title="editing ? '编辑团购商品' : '新建团购商品'" submit-label="保存" :loading="saving" @submit="save">
      <div class="grid grid-cols-2 gap-4">
        <UFormField label="平台">
          <USelect v-if="!editing" v-model="platform" :items="platformItems" class="w-full" aria-label="平台" />
          <p v-else class="flex min-h-11 items-center">{{ platformLabel(editing.platform) }}</p>
        </UFormField>
        <UFormField label="平台购买价"><UInput v-model="purchasePrice" inputmode="decimal" aria-label="平台购买价" class="w-full" /></UFormField>
      </div>
      <UFormField label="商品名称"><UInput v-model="name" :maxlength="200" aria-label="商品名称" class="w-full" /></UFormField>
      <UFormField label="对应门店项目"><USelect v-model="itemID" :items="itemItems" class="w-full" aria-label="对应门店项目" placeholder="选择项目" /></UFormField>
      <USwitch v-if="editing" v-model="active" label="启用" />
    </FormModal>
  </div>
</template>

<style scoped>
.lines { table-layout: fixed; }
.lines :is(th, td):nth-child(3) { width: 120px; }
</style>
