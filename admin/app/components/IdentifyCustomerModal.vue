<script setup lang="ts">
import type { components } from '~/utils/api'
import { scanIntent, scanQuery } from '~/utils/scanInput'

// 给散客补手机号：收银当前单和顾客页的散客单共用。
// 输满 11 位就查这个号码有没有档案：没有就在原档案上补号，可以顺手填称呼；
// 有就把那位的名字摆出来核对，点了才归入他名下（归入后不能撤销，所以不自动归）。
type Customer = components['schemas']['Customer']

const emit = defineEmits<{ identified: [customer: Customer, unidentifiedID: string] }>()
const api = useApi()
const toast = useToast()
const form = useModalForm()
const { open, saving } = form

const target = ref('')
const description = ref('')
const phone = ref('')
const name = ref('')
const found = ref<Customer | null>(null)
// 查过的号码：改了号就要重查，没查清之前不能保存。
const checked = ref('')
const checkFailed = ref('')
const lookupGuard = useRequestGuard()

const number = computed(() => scanQuery(phone.value))
const complete = computed(() => scanIntent(phone.value) === 'phone')
const ready = computed(() => complete.value && checked.value === number.value)
const who = computed(() => found.value ? customerLabel(found.value) : '')
const blocked = computed(() => ready.value ? '' : complete.value ? checkFailed.value ? '号码未核对' : '正在核对号码' : '请输入 11 位手机号')

function begin(customerID: string, about = '') {
  form.begin(() => {
    target.value = customerID
    description.value = about
    phone.value = ''
    name.value = ''
    reset()
  })
}

function reset() {
  lookupGuard.invalidate()
  found.value = null
  checked.value = ''
  checkFailed.value = ''
}

async function lookup() {
  reset()
  if (!complete.value) return
  const current = lookupGuard.next()
  const asked = number.value
  const { data, error } = await api.POST('/api/ops/search_customers', { body: { query: asked, include_unidentified: false, limit: 1 } })
  if (!current()) return
  if (!data) {
    checkFailed.value = errorText(error)
    return
  }
  found.value = data.items[0] ?? null
  checked.value = asked
}

watch(number, () => void lookup())
watch(open, (value) => {
  if (!value) lookupGuard.invalidate()
})

async function save() {
  if (!ready.value) return
  const id = target.value
  const existing = found.value
  await form.post(
    () => api.POST('/api/ops/identify_customer', {
      body: { id, phone: number.value, ...(existing ? { existing_id: existing.id } : { name: name.value.trim() || undefined }) }
    }),
    () => {
      open.value = false
      toast.add({ title: existing ? `已归入${customerLabel(existing)}` : '手机号已保存', color: 'success' })
    },
    // 弹窗中途关掉也已经存上了，外面照样要重读。
    { onSaved: customer => emit('identified', customer, id) }
  )
}

defineExpose({ begin })
</script>

<template>
  <FormModal
    v-model:open="open"
    title="补手机号"
    :description="description || undefined"
    :submit-label="found ? '归入该顾客' : '保存'"
    :loading="saving"
    :blocked="blocked"
    submit-testid="identify-save"
    @submit="save"
  >
    <form class="space-y-5" @submit.prevent="save">
      <UFormField label="手机号">
        <UInput v-model="phone" type="tel" autofocus autocomplete="off" class="w-full" :ui="{ base: 'tabular-nums' }" />
      </UFormField>
      <LoadError v-if="checkFailed" title="号码核对失败" :hint="checkFailed" @retry="lookup" />
      <div v-else-if="found" role="status" data-testid="identify-found">
        <p class="text-sm text-muted">该号码已有档案</p>
        <p class="mt-1 text-figure font-semibold wrap-anywhere">{{ who }}</p>
        <p class="mt-1 text-meta text-muted">归入后不可撤销，请先与顾客核对姓名</p>
      </div>
      <UFormField v-else label="称呼" hint="选填">
        <UInput v-model="name" placeholder="例如：陈小姐" maxlength="100" class="w-full" />
      </UFormField>
      <button type="submit" class="hidden" aria-hidden="true" tabindex="-1" />
    </form>
  </FormModal>
</template>
