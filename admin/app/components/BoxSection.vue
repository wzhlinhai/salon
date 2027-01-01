<script setup lang="ts">
// 页面上的一块：浅灰细边框，标题和切换单独一行，下面一道细线，再是内容。没标题时只有框。
// 内容三种留白：平常一段；rows 是一行一条的列表，行自带上下空；flush 是表格，铺满整框（表格样式见 main.css 的 .table-flush）。
// sub：页面自己另有标题时（设置）用 h3。里面直接放 fact 行时，首尾两行不留多余的线和空。
defineProps<{ title?: string, rows?: boolean, flush?: boolean, sub?: boolean }>()
</script>

<template>
  <section class="min-w-0 rounded-card border border-fill-hover">
    <header v-if="title || $slots.title" class="flex min-h-12 flex-wrap items-center gap-x-4 gap-y-1 px-5 py-1.5">
      <slot name="title"><component :is="sub ? 'h3' : 'h2'" class="text-base font-semibold">{{ title }}</component></slot>
      <div v-if="$slots.aside" class="ms-auto flex items-center gap-4 text-meta text-muted tabular-nums"><slot name="aside" /></div>
    </header>
    <div
      class="empty:hidden [&>.fact:first-child]:border-0 [&>.fact:first-child]:pt-0 [&>.fact:last-child]:pb-0"
      :class="[flush ? 'table-flush overflow-hidden rounded-b-card' : rows ? 'px-5 pt-1.5 pb-2' : 'px-5 pt-4 pb-5', (title || $slots.title) && 'border-t border-line']"
    >
      <slot />
    </div>
  </section>
</template>
