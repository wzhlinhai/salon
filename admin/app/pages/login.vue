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

<!-- 左边一面酒红写店名和问候，右边是账号密码和一个实心按钮；窄屏上下排。 -->
<template>
  <main class="grid min-h-dvh bg-page lg:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
    <!-- 左边是外壳的酒红，登录后它收成侧栏；窄屏只留顶上一条。 -->
    <div class="flex items-end bg-rail px-6 py-6 text-white sm:px-10 lg:py-10">
      <h1 class="text-title">本店</h1>
    </div>
    <div class="flex px-6 py-10 sm:px-10">
      <div class="m-auto w-full max-w-sm">
        <p class="mb-6 text-figure font-semibold" data-testid="login-greeting">{{ greeting }}</p>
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
