<script setup lang="ts">
import { blockItems } from '~/utils/settingsPages'

// 一块规则：一个框，小标题加几行，一次只展开一行。bare：外面已经有框，只出行。
const BoxSection = resolveComponent('BoxSection')
const props = defineProps<{ section: string, block: string, title?: string, bare?: boolean }>()
const { settings } = useSettingsPage()
const rows = computed(() => blockItems(settings.value, props.section, props.block))
const opened = ref('')
</script>

<template>
  <component :is="bare ? 'div' : BoxSection" v-if="rows.length" v-bind="bare ? {} : { title, rows: true, sub: true }" :data-block="block">
    <SettingRow v-for="s in rows" :key="s.key" :setting="s" :open="opened === s.key" @toggle="opened = opened === s.key ? '' : s.key" />
  </component>
</template>
