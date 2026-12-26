<script setup lang="ts">
// 敞开的一页：不加纸框，居中一窄栏。没权限说清找谁，一句话、回到今天。外壳不写大标题（bare），纸上这句就是标题。
definePageMeta({ title: '无权限', bare: true })
</script>

<template>
  <div class="mx-auto mt-24 max-w-sm text-center" data-testid="forbidden">
    <h1 class="text-title font-semibold">无访问权限</h1>
    <p class="mt-2 text-base text-pretty text-muted">当前角色无权访问此页面，请联系老板或店长授权。</p>
    <UButton to="/" color="neutral" variant="ghost" class="mt-6">回到今天</UButton>
  </div>
</template>
