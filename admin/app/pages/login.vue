<script setup lang="ts">
definePageMeta({ title: '登录' })

const form = reactive({ account: '', password: '' })
const error = ref('')
const plain = ref(false)
const box = useTemplateRef<HTMLElement>('box')
const check = useFieldErrors()
const { errors } = check
const login = useGuardedAction()
const { busy: loading } = login

async function submit() {
  error.value = ''
  check.clear()
  if (!form.account.trim()) errors.account = '请填写账号'
  if (!form.password) errors.password = '请填写密码'
  const missing = Object.keys(errors)[0]
  if (missing) return check.focus(box.value, missing)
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

<!-- 左边是此刻的钟点和一天的排班，右边是店名、账号密码和一个实心按钮；窄屏只留顶上的日期和钟点。 -->
<template>
  <main class="grid min-h-dvh bg-page max-lg:grid-rows-[auto_1fr] lg:grid-cols-[minmax(0,1.35fr)_minmax(0,1fr)]">
    <LoginBlocks class="max-h-dvh lg:sticky lg:top-0 lg:h-dvh" />
    <div class="flex px-6 py-10 sm:px-10">
      <div class="m-auto w-full max-w-80">
        <h1 class="text-sum text-balance">{{ storeName || greeting }}</h1>
        <p class="mt-1 text-base text-muted" data-testid="login-greeting">{{ storeName ? `${greeting}，请登录` : '登录门店后台' }}</p>
        <form ref="box" class="mt-8 space-y-5" novalidate @submit.prevent="submit">
          <UFormField label="账号" :error="errors.account" data-field="account"><UInput v-model="form.account" class="w-full" aria-label="账号" autocomplete="username" autofocus @update:model-value="check.clear('account')" /></UFormField>
          <UFormField label="密码" :error="errors.password" data-field="password">
            <UInput v-model="form.password" :type="plain ? 'text' : 'password'" class="w-full" :ui="{ base: 'pe-10' }" aria-label="密码" autocomplete="current-password" @update:model-value="check.clear('password')">
              <!-- 名字里不带「密码」：读屏和测试按「密码」找到的只有输入框。 -->
              <template #trailing><button type="button" class="tap-area flex items-center text-dimmed hover:text-default" :aria-label="plain ? '隐藏明文' : '显示明文'" :aria-pressed="plain" @click="plain = !plain"><UIcon :name="plain ? 'i-lucide-eye-off' : 'i-lucide-eye'" class="size-4" aria-hidden="true" /></button></template>
            </UInput>
          </UFormField>
          <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
          <UButton type="submit" block :loading="loading" class="mt-3">登录</UButton>
        </form>
      </div>
    </div>
  </main>
</template>
