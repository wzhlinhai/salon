<script setup lang="ts">
// 规则目录：偶尔改一次的东西都在这里，一行一件，大字写名字，后面一句说它管什么。
definePageMeta({ title: '规则' })

const { can } = useMe()
const rules = computed(() => navItems.filter(item => item.area === '规则' && (!item.permission || can(item.permission))))
</script>

<template>
  <nav aria-label="规则目录" data-testid="rules-list" class="grid gap-x-16 border-t-2 border-inverted lg:grid-cols-2">
    <NuxtLink
      v-for="item in rules"
      :key="item.to"
      :to="item.to"
      class="group flex min-h-24 flex-col justify-center gap-1 border-b border-default py-5 hover:border-inverted"
    >
      <span data-nav-label class="font-display text-title font-thin group-hover:font-extrabold group-focus-visible:font-extrabold">{{ item.label }}</span>
      <span class="text-sm text-muted">{{ item.about }}</span>
    </NuxtLink>
  </nav>
</template>
