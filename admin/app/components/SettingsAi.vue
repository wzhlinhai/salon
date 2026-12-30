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
    <div class="space-y-12">
      <section v-for="group in groups" :key="group.key" :data-ai-subgroup="group.key">
        <h3 class="mb-1 text-lead font-semibold">{{ group.label }}</h3>
        <SettingRow v-for="s in group.items" :key="s.key" :setting="s" :open="opened === s.key" @toggle="toggle(s.key)" />
      </section>
      <section v-if="limits" data-ai-subgroup="budget">
        <button type="button" class="flex min-h-8 w-full items-center gap-2 text-start" :aria-expanded="showLimits" data-testid="ai-advanced-toggle" @click="showLimits = !showLimits">
          <h3 class="text-lead font-semibold">{{ limits.label }}</h3>
          <span class="text-sm text-dimmed">{{ limits.items.length }} 项</span>
          <UIcon name="i-lucide-chevron-down" class="ms-auto size-4 text-dimmed transition-transform" :class="showLimits && 'rotate-180'" aria-hidden="true" />
        </button>
        <FoldBox>
          <div v-if="showLimits">
            <SettingRow v-for="s in limits.items" :key="s.key" :setting="s" :open="opened === s.key" @toggle="toggle(s.key)" />
          </div>
        </FoldBox>
      </section>
      <AiUsage v-if="editable" />
    </div>
  </div>
</template>
