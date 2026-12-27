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

// 这台电脑上次登录的店；头一回登录还不知道是哪家，标题就写问候。
const storeName = localStorage.getItem(STORE_NAME_KEY)
// 一句问候：按钟点换。
const greeting = (() => {
  const hour = Math.floor(storeClock(new Date()).minutes / 60)
  if (hour < 5) return '晚上好'
  if (hour < 12) return '早上好'
  if (hour < 18) return '下午好'
  return '晚上好'
})()
</script>

<!-- 左边一面「今天」的台面（和首页同一套状态颜色），右边是店名、账号密码和一个实心按钮；窄屏台面只留顶上一条。 -->
<template>
  <main class="grid min-h-dvh bg-page max-lg:grid-rows-[28dvh_1fr] lg:grid-cols-2">
    <LoginBlocks class="size-full max-h-dvh lg:sticky lg:top-0" />
    <div class="flex px-6 py-10 sm:px-10">
      <div class="m-auto w-full max-w-80">
        <h1 class="text-amount text-balance">{{ storeName || greeting }}</h1>
        <p v-if="storeName" class="mt-1 text-base text-muted" data-testid="login-greeting">{{ greeting }}</p>
        <form class="mt-8 space-y-4" @submit.prevent="submit">
          <UFormField label="账号"><UInput v-model="form.account" class="w-full" aria-label="账号" autocomplete="username" autofocus /></UFormField>
          <UFormField label="密码"><UInput v-model="form.password" type="password" class="w-full" aria-label="密码" autocomplete="current-password" /></UFormField>
          <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
          <UButton type="submit" block :loading="loading" class="mt-3">登录</UButton>
        </form>
      </div>
    </div>
  </main>
</template>
