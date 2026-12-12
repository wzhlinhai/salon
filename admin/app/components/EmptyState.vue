<script setup lang="ts">
import type { SpotArtName } from '~/utils/art'

// 全站一种空状态（DESIGN.md 空状态）：靠左、灰字一句话说现在是什么情况，可选一句提示和能解决它的那个按钮。
// 整页空时传 art，上面放一张小插画、上下多留白；页头已经画了插画（页面元数据 art）时不再画，一屏最多一张；
// 工作台页（收银、预约、轮牌）站着用、一屏要留给列，空状态也不画插画（设计审查 P2-19）。
// 列表里、框里、下拉里的空不传 art，就是一行灰字；在有内边距的框里由外面用 class 补左右边距（如 px-3）。出错时传 icon。
const props = defineProps<{ title: string, hint?: string, icon?: string, art?: SpotArtName }>()
const route = useRoute()
const shownArt = computed(() => route.meta.art || route.meta.workbench ? undefined : props.art)
</script>

<template>
  <div class="flex flex-col items-start gap-1 text-sm" :class="shownArt ? 'py-6' : 'py-2'" data-testid="empty-state">
    <SpotArt v-if="shownArt" :name="shownArt" class="-ml-1 mb-2 w-16" />
    <UIcon v-else-if="icon" :name="icon" class="mb-1 size-5 text-dimmed" aria-hidden="true" />
    <p class="text-muted text-pretty">{{ title }}</p>
    <p v-if="hint" class="text-meta text-pretty text-dimmed">{{ hint }}</p>
    <div v-if="$slots.default" class="mt-2 flex flex-wrap gap-2">
      <slot />
    </div>
  </div>
</template>
