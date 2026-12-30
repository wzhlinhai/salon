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

// 收银电脑常常开着这一页过夜，问候跟着钟点自己换。
const greeting = ref(greetingAt(new Date()))
const timer = setInterval(() => {
  greeting.value = greetingAt(new Date())
}, 30_000)
onBeforeUnmount(() => clearInterval(timer))
</script>

<!-- 左边是和侧栏一样的浅灰，正中是店里的招牌；右边是问候、账号密码和一个实心按钮。窄屏招牌收成顶上一条。 -->
<template>
  <main class="grid min-h-dvh bg-page max-lg:grid-rows-[auto_1fr] lg:grid-cols-[minmax(0,1.35fr)_minmax(0,1fr)]">
    <div class="grid place-items-center bg-side px-10 py-12 text-highlighted lg:sticky lg:top-0 lg:h-dvh">
      <StoreSign class="w-full max-w-60 lg:w-3/5 lg:max-w-xl" />
    </div>
    <div class="flex px-6 py-10 sm:px-10">
      <div class="m-auto w-full max-w-70">
        <h1 class="font-greeting text-sum font-medium whitespace-nowrap" data-testid="login-greeting">{{ greeting }}</h1>
        <form ref="box" class="mt-8 space-y-5" novalidate @submit.prevent="submit">
          <UFormField label="账号" :error="errors.account" data-field="account"><UInput v-model="form.account" class="w-full" :ui="{ base: 'h-9' }" aria-label="账号" autocomplete="username" autofocus @update:model-value="check.clear('account')" /></UFormField>
          <UFormField label="密码" :error="errors.password" data-field="password">
            <UInput v-model="form.password" :type="plain ? 'text' : 'password'" class="w-full" :ui="{ base: 'h-9 pe-10' }" aria-label="密码" autocomplete="current-password" @update:model-value="check.clear('password')">
              <!-- 名字里不带「密码」：读屏和测试按「密码」找到的只有输入框。 -->
              <template #trailing><button type="button" class="tap-area flex items-center text-dimmed hover:text-default" :aria-label="plain ? '隐藏明文' : '显示明文'" :aria-pressed="plain" @click="plain = !plain"><UIcon :name="plain ? 'i-lucide-eye-off' : 'i-lucide-eye'" class="size-4" aria-hidden="true" /></button></template>
            </UInput>
          </UFormField>
          <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
          <UButton type="submit" block :loading="loading" class="mt-3 h-9">登录</UButton>
        </form>
      </div>
    </div>
  </main>
</template>
