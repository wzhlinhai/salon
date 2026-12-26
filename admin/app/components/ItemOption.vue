<script setup lang="ts">
// 新建预约和开单里可选的一个项目：色块、名字，右边写要做多久（开单写标价，走插槽）。名字长了自己折行，右边那个数一直靠右对齐。
defineProps<{ item: { id: string, name: string, kind: string, duration_minutes: number }, checked: boolean }>()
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
    <ItemMark :ids="[item.id]" :goods="item.kind === 'goods'" />
    <span class="min-w-0 flex-1 text-pretty" data-testid="item-option-name">{{ item.name }}</span>
    <UIcon v-if="checked" name="i-lucide-check" class="size-4 shrink-0" aria-hidden="true" />
    <span class="shrink-0 text-meta text-muted tabular-nums"><slot><template v-if="item.duration_minutes">{{ item.duration_minutes }} 分钟</template></slot></span>
  </button>
</template>
