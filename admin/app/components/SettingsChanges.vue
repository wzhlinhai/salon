<script setup lang="ts">
import { ruleValueText } from '~/utils/settingsPages'

// 修改记录：谁在什么时候把哪一条从什么改成什么。
const api = useApi()
const { settings } = useSettingsPage()
const changes = useCursorList(async (beforeId) => {
  const { data, error } = await api.POST('/api/ops/list_setting_changes', { body: { before_id: beforeId } })
  return { data: data?.changes, error }
})
onMounted(() => changes.reload())

function text(key: string, value: unknown) {
  const setting = settings.value.find(s => s.key === key)
  return (setting ? ruleValueText(setting, value) : String(value)) || '空'
}
</script>

<template>
  <div data-testid="settings-changes">
    <SettingsHead title="修改记录" />
    <ListSkeleton v-if="changes.loading.value && !changes.items.value.length" />
    <EmptyState v-else-if="!changes.items.value.length" title="暂无修改记录" />
    <div v-else class="table-box">
      <table class="roster">
        <thead><tr><th scope="col">设置</th><th scope="col">改动</th><th scope="col">生效日期</th><th scope="col" class="text-right">修改人</th></tr></thead>
        <tbody>
          <tr v-for="c in changes.items.value" :key="c.id">
            <td class="font-medium">{{ c.label }}</td>
            <td><span class="text-dimmed">{{ text(c.key, c.old_value) }} → </span>{{ text(c.key, c.value) }}{{ c.is_default ? '（恢复默认）' : '' }}</td>
            <td class="whitespace-nowrap">{{ c.effective_from }}</td>
            <td class="text-right whitespace-nowrap">{{ c.changed_by.name }}<p>{{ storeDateTimeCell(c.changed_at) }}</p></td>
          </tr>
        </tbody>
      </table>
    </div>
    <UButton v-if="changes.hasMore.value" :loading="changes.loading.value" color="neutral" variant="ghost" class="mt-4" @click="changes.loadMore">加载更多</UButton>
  </div>
</template>
