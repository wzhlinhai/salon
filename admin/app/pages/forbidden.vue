<script setup lang="ts">
// 敞开的一页：不加纸框，居中一窄栏。没权限说清找谁，一幅小画、一句话、回到今天。外壳不写大标题（bare），纸上这句就是标题。
definePageMeta({ title: '无权限', bare: true })
</script>

<template>
  <div class="mx-auto mt-16 max-w-sm px-8 py-10 text-center" data-testid="forbidden">
    <UIcon name="i-lucide-shield-alert" class="mx-auto mb-4 size-8 text-muted" aria-hidden="true" />
    <h1 class="text-figure font-semibold">没有权限</h1>
    <p class="mt-2 text-sm text-pretty text-muted">你的角色看不了这一页。需要的话，请老板或店长帮你开权限。</p>
    <UButton to="/" color="neutral" variant="ghost" class="mt-6" icon="i-lucide-arrow-left">回到今天</UButton>
  </div>
</template>
