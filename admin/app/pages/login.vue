<script setup lang="ts">
definePageMeta({ title: '登录' })

const form = reactive({ account: '', password: '' })
const error = ref('')
const login = useGuardedAction()
const { busy: loading } = login

async function submit() {
  error.value = ''
  await login.run(async (request) => {
    const { data, error: err } = await useApi().POST('/api/auth/login', { body: form })
    if (!request()) return
    if (!data) {
      error.value = errorText(err)
      return
    }
    setToken(data.token)
    await useMe().load()
    if (!request()) return
    await navigateTo('/')
  })
}

// 一句问候：按钟点换，早上是开门。
const greeting = (() => {
  const hour = Math.floor(storeClock(new Date()).minutes / 60)
  if (hour < 5) return '夜深了，辛苦了'
  if (hour < 12) return '早上好，开门啦'
  if (hour < 18) return '下午好'
  return '晚上好，辛苦了'
})()
</script>

<!-- 左边一面色块（四种项目，和「今天」画面同一种形状），右边是店名、账号密码和一个实心按钮；窄屏色块只留顶上一条。 -->
<template>
  <main class="grid min-h-dvh bg-page max-lg:grid-rows-[28dvh_1fr] lg:grid-cols-2">
    <LoginBlocks class="size-full max-h-dvh lg:sticky lg:top-0" />
    <div class="flex px-6 py-10 sm:px-10">
      <div class="m-auto w-full max-w-sm">
        <h1 class="font-display text-amount font-thin tracking-tighter">本店</h1>
        <p class="mt-2 mb-8 font-display text-lead font-extrabold" data-testid="login-greeting">{{ greeting }}</p>
        <form class="space-y-4" @submit.prevent="submit">
          <UFormField label="账号"><UInput v-model="form.account" size="lg" class="w-full" aria-label="账号" autocomplete="username" autofocus /></UFormField>
          <UFormField label="密码"><UInput v-model="form.password" size="lg" type="password" class="w-full" aria-label="密码" autocomplete="current-password" /></UFormField>
          <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
          <UButton type="submit" size="lg" block :loading="loading" class="mt-2">登录</UButton>
        </form>
        <p class="mt-6 text-meta text-pretty text-muted">用店里给你开的账号登录，忘了密码请找店长重置</p>
      </div>
    </div>
  </main>
</template>
