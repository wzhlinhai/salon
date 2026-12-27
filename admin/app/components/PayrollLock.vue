<script setup lang="ts">
import type { components } from '~/utils/api'

// 提前锁定某月工资：锁月接口只收月份，提交前重读一遍，哪怕只改了某个人的明细也退回去重新核对。
type Payroll = components['schemas']['Payroll']
const props = defineProps<{ payroll: Payroll | undefined, lockable: boolean, missing: string[] }>()
// reread：重读到的工资表和确认时不同；locked：锁好了；failed：重读失败。
const emit = defineEmits<{ reread: [payroll: Payroll], locked: [payroll: Payroll], failed: [message: string] }>()

const api = useApi()
const toast = useToast()
const form = useModalForm()
const { open, saving } = form
const preview = shallowRef<Payroll>()
const ready = computed(() => props.lockable && !!props.payroll && !props.payroll.locked && preview.value === props.payroll)

// 工资表刷新过，旧的确认作废。
watch(() => props.payroll, () => {
  if (!saving.value) open.value = false
})

function ask() {
  form.begin(() => {
    preview.value = props.payroll
  })
}

defineExpose({ ask })

async function lock() {
  await form.save(async (current) => {
    const seen = preview.value
    if (!seen || !ready.value) return
    const body = { month: seen.month }
    const fresh = await api.POST('/api/ops/get_payroll', { body })
    if (!current() || !ready.value) return
    if (fresh.data?.month !== seen.month) {
      open.value = false
      emit('failed', fresh.error ? errorText(fresh.error) : '工资表月份不符，请重新加载')
      return
    }
    if (JSON.stringify(fresh.data) !== JSON.stringify(seen)) {
      open.value = false
      toast.add({ title: fresh.data.locked ? '本月工资已锁定' : '工资表已变化，请重新核对后再锁定', color: 'warning' })
      emit('reread', fresh.data)
      return
    }
    const { data, error } = await api.POST('/api/ops/lock_payroll_month', { body })
    if (error) {
      if (current()) toast.add({ title: errorText(error), color: 'error' })
      return
    }
    if (current()) {
      toast.add({ title: '已锁定', color: 'success' })
      open.value = false
    }
    emit('locked', data)
  })
}
</script>

<template>
  <FormModal v-if="preview" v-model:open="open" :title="`提前锁定 ${monthLabel(preview.month)}`" body-class="" submit-label="锁定" submit-color="error" :disabled="!ready" :loading="saving" @submit="lock">
    <p>锁定后本月提成、底薪和加减项不可修改，且不可撤销；如需更正，在后续月份用加减项处理。</p>
    <p class="mt-3">全店应发 {{ yuan(preview.totals.total) }}</p>
    <!-- 还有人缺卡时锁前再提一次：锁上以后考勤不再改得进这个月的工资。 -->
    <p v-if="missing.length" class="mt-2 font-medium" data-testid="lock-missing">还有 {{ missing.length }} 人缺卡未处理：{{ missing.join('，') }}。锁定后补卡不影响本月工资。</p>
  </FormModal>
</template>
