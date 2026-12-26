<script setup lang="ts">
// 规则目录：偶尔改一次的东西都在这里，按项目、人员、门店分三栏。
definePageMeta({ title: '规则' })

const { can } = useMe()
const GROUPS = [
  { title: '项目与卡', paths: ['/items', '/card-types', '/groupbuy-deals'] },
  { title: '员工', paths: ['/staff', '/commission', '/options', '/roles'] },
  { title: '门店与 AI', paths: ['/settings', '/ai-memory', '/ai-runs'] }
]
const rules = computed(() => navItems.filter(item => item.area === '规则' && (!item.permission || can(item.permission))))
const groups = computed(() => GROUPS.map(group => ({ ...group, items: rules.value.filter(item => group.paths.includes(item.to)) })).filter(group => group.items.length))
</script>

<template>
  <nav aria-label="规则目录" data-testid="rules-list" class="grid gap-x-18 gap-y-11 pt-4 lg:grid-cols-3">
    <section v-for="group in groups" :key="group.title">
      <h2 class="mb-1 text-lead font-semibold">{{ group.title }}</h2>
      <NuxtLink v-for="item in group.items" :key="item.to" :to="item.to" class="-mx-3 flex min-h-14 items-center justify-between border-b border-line px-3 text-base font-medium hover:bg-row-hover">
        <span data-nav-label>{{ item.label }}</span>
        <UIcon name="i-lucide-chevron-right" class="size-4 text-dimmed" aria-hidden="true" />
      </NuxtLink>
    </section>
  </nav>
</template>
