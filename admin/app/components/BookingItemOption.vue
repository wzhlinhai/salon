<script setup lang="ts">
// 新建预约里的一个项目，一行一个：色块、名字、要做多久。名字长了自己折行，时长一直靠右对齐。
defineProps<{ item: { id: string, name: string, duration_minutes: number }, checked: boolean }>()
const emit = defineEmits<{ toggle: [] }>()
</script>

<template>
  <button
    type="button"
    role="checkbox"
    :aria-checked="checked"
    class="flex min-h-9 w-full items-center gap-3 rounded-md px-3 py-2 text-start text-sm transition-colors focus-visible:outline-2 focus-visible:outline-primary pointer-coarse:min-h-11"
    :class="checked ? 'bg-picked text-picked-text' : 'text-default hover:bg-hover'"
    @click="emit('toggle')"
  >
    <ItemMark :ids="[item.id]" />
    <span class="min-w-0 flex-1 text-pretty">{{ item.name }}</span>
    <UIcon v-if="checked" name="i-lucide-check" class="size-4 shrink-0" aria-hidden="true" />
    <span v-if="item.duration_minutes" class="shrink-0 text-meta text-muted tabular-nums">{{ item.duration_minutes }} 分钟</span>
  </button>
</template>
