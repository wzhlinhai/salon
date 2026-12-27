<script setup lang="ts">
import type { ShopFigures } from '~/composables/useShopFigures'

// 本月到今天的实收，和上月同期比，一行说完；要细看点进经营页。没读到时整行就是报错。
const props = defineProps<{ figures: ShopFigures }>()

const now = computed(() => props.figures.month.value)
const past = computed(() => props.figures.lastMonth.value)
const gap = computed(() => now.value && past.value ? Number(now.value.service_revenue) - Number(past.value.service_revenue) : null)
</script>

<template>
  <NuxtLink v-if="now" to="/reports" class="group mt-5 flex items-baseline gap-4 border-t border-line pt-4 text-base tabular-nums" data-testid="home-month">
    <span class="text-muted group-hover:text-default">本月实收</span>
    <b class="font-medium">{{ yuan(now.service_revenue) }}</b>
    <span v-if="gap !== null" class="ms-auto text-meta text-muted">{{ gap ? `较上月同期${gap > 0 ? '多' : '少'} ${yuan(Math.abs(gap))}` : '和上月同期持平' }}</span>
  </NuxtLink>
  <LoadError v-else-if="figures.monthFailed.value" class="mt-5" title="本月实收加载失败" :hint="figures.monthFailed.value" data-testid="home-month-unread" @retry="figures.load()" />
</template>
