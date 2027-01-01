<script setup lang="ts">
import { aiSettingSubgroups, blockItems } from '~/utils/settingsPages'

// AI 助理：先是哪些事它能直接做、草稿谁来确认，再是什么时候提醒、提醒谁；费用和运行限制平时收着，下面跟着用量。
const { settings, editable, flash } = useSettingsPage()
const groups = computed(() => {
  const all = aiSettingSubgroups(blockItems(settings.value, 'ai', 'ai'))
  const first = ['direct', 'confirm']
  return [...first.flatMap(key => all.filter(g => g.key === key)), ...all.filter(g => !first.includes(g.key) && g.key !== 'budget')]
})
const limits = computed(() => aiSettingSubgroups(blockItems(settings.value, 'ai', 'ai')).find(g => g.key === 'budget'))
const showLimits = ref(false)
const opened = ref('')
const toggle = (key: string) => {
  opened.value = opened.value === key ? '' : key
}

// 从搜索跳到收着的那几项时自动展开。
watch(flash, (key) => {
  if (key && limits.value?.items.some(s => s.key === key)) showLimits.value = true
}, { immediate: true })
</script>

<template>
  <div>
    <SettingsHead title="AI 助理" />
    <div class="space-y-6">
      <BoxSection v-for="group in groups" :key="group.key" :title="group.label" rows sub :data-ai-subgroup="group.key">
        <SettingRow v-for="s in group.items" :key="s.key" :setting="s" :open="opened === s.key" @toggle="toggle(s.key)" />
      </BoxSection>
      <BoxSection v-if="limits" flush data-ai-subgroup="budget">
        <template #title>
          <button type="button" class="flex min-h-9 flex-1 items-center gap-2 text-start" :aria-expanded="showLimits" data-testid="ai-advanced-toggle" @click="showLimits = !showLimits">
            <h3 class="text-base font-semibold">{{ limits.label }}</h3>
            <span class="text-sm text-dimmed">{{ limits.items.length }} 项</span>
            <UIcon name="i-lucide-chevron-down" class="ms-auto size-4 text-dimmed transition-transform" :class="showLimits && 'rotate-180'" aria-hidden="true" />
          </button>
        </template>
        <FoldBox>
          <div v-if="showLimits" class="px-5 pt-1.5 pb-2">
            <SettingRow v-for="s in limits.items" :key="s.key" :setting="s" :open="opened === s.key" @toggle="toggle(s.key)" />
          </div>
        </FoldBox>
      </BoxSection>
      <AiUsage v-if="editable" />
    </div>
  </div>
</template>
