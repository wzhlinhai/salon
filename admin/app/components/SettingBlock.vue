<script setup lang="ts">
import { blockItems } from '~/utils/settingsPages'

// 一块规则：小标题加几行，一次只展开一行。
const props = defineProps<{ section: string, block: string, title?: string }>()
const { settings } = useSettingsPage()
const rows = computed(() => blockItems(settings.value, props.section, props.block))
const opened = ref('')
</script>

<template>
  <section v-if="rows.length" :data-block="block">
    <h3 v-if="title" class="mb-1 text-lead font-semibold">{{ title }}</h3>
    <SettingRow v-for="s in rows" :key="s.key" :setting="s" :open="opened === s.key" @toggle="opened = opened === s.key ? '' : s.key" />
  </section>
</template>
