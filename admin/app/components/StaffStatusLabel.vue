<script setup lang="ts">
import type { StaffStatus } from '~/utils/staffFloor'

// 一位员工此刻的状态（轮到 / 服务中·至几点 / 几点有约 / 休息到几点…），见 utils/staffFloor.ts。
// 首页「在岗」、轮牌页、开单派人下拉共用：轮到、服务中是深色加粗的字，其余灰字，都不做成彩色标签（DESIGN.md）。
defineProps<{ status: StaffStatus | null }>()
</script>

<template>
  <span v-if="status" class="whitespace-nowrap text-meta" :class="status.strong ? 'font-semibold text-default' : 'text-muted'" data-testid="staff-status">{{ status.text }}</span>
</template>
