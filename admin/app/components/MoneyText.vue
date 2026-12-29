<script setup lang="ts">
import { moneyParts } from '~/utils/money'

// 大号金额：¥ 和角分收小，整数当主角；角分是 .00 时再淡一档，有零头时和整数一样深。
// 只给单独一行的大数字用，列表和表格里的金额仍是一样大的数字，小数点才对得齐。whole：整数不带小数。
const props = defineProps<{ value: string | number | null | undefined, whole?: boolean }>()
const parts = computed(() => moneyParts(props.value, props.whole))
</script>

<template>
  <span class="money">{{ parts.sign }}<small>¥</small>{{ parts.digits }}<small v-if="parts.cents" :class="parts.cents === '.00' && 'text-dimmed'">{{ parts.cents }}</small></span>
</template>
