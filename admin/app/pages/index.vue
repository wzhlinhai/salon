<script setup lang="ts">
// 首页：先一眼看清今天（做了多少、谁在忙到几点），再看接下来两小时；右边是待处理、该回访的和在岗的人。
// 管店、收银、派轮牌的人看全店；其余员工看自己的那一条，加上今天的业绩提成。有打卡权限的没打卡时最上面提醒一句。
definePageMeta({ title: '首页' })

const toast = useToast()
const api = useApi()
const { me, can } = useMe()

const wholeStore = computed(() => can('report.view') || can('payment.collect') || can('queue.operate'))

// 读不到营业日时「接下来」整块出不来：原地给「重试」（settingsError），别只弹一条提示留一片空白。
const { businessDate, error: settingsError, load: loadSettings } = useStoreToday()
const attendanceGuard = useRequestGuard()
const { clockIn: todayClockIn, known: punchKnown, punching, punch, remember: rememberClockIn } = usePunch()
// 考勤没读出来时也要露出打卡按钮：读完（成功或失败）才决定。
const attendanceTried = ref(false)
// 色带、「接下来」和「在岗」看同一份今天。
const day = useStoreDay(() => businessDate.value, () => wholeStore.value ? undefined : me.value?.staff.id)
const totals = computed(() => day.totals.value)
// 有轮牌操作权限但还没启用队列或今天还没人到岗时，右栏给一句安静的引导，避免 1280 宽屏右侧完全留空。
const rotationGuard = useRequestGuard()
const rotationState = ref<'unknown' | 'active' | 'empty' | 'none'>('unknown')

async function loadRotationHint() {
  if (!can('queue.operate')) {
    rotationState.value = 'unknown'
    return
  }
  const current = rotationGuard.next()
  const queues = await api.POST('/api/ops/list_rotation_queues', { body: {} })
  if (!current() || !queues.data) return
  const queue = queues.data.entries.find(row => row.active)
  if (!queue) {
    rotationState.value = 'none'
    return
  }
  const { data } = await api.POST('/api/ops/get_rotation', { body: { queue_id: queue.id } })
  if (!current() || !data) return
  rotationState.value = data.entries.some(turn => turn.status !== 'off') ? 'active' : 'empty'
}

const greeting = computed(() => {
  const hour = Math.floor(storeClock(new Date()).minutes / 60)
  if (hour < 5) return '夜深了'
  if (hour < 12) return '早上好'
  if (hour < 18) return '下午好'
  return '晚上好'
})

async function loadAttendance() {
  if (!can('attendance.clock') || !businessDate.value) return
  const current = attendanceGuard.next()
  const before = todayClockIn.value
  const { data, error } = await api.POST('/api/ops/list_my_attendance', { body: { month: businessDate.value.slice(0, 7) } })
  if (!current()) return
  attendanceTried.value = true
  if (!data) {
    toast.add({ title: errorText(error), color: 'error' })
    return
  }
  const day = data.days.find(row => row.business_date === businessDate.value)
  // 请求期间在个人菜单里打过卡，就以那次打卡为准。
  if (todayClockIn.value !== before) return
  rememberClockIn(day?.clock_in ?? null)
}

async function retrySettings() {
  void loadRotationHint()
  await loadSettings()
  await loadAttendance()
}

onMounted(retrySettings)
</script>

<template>
  <div class="w-full">
    <header class="mb-6 flex flex-wrap items-baseline justify-between gap-x-8 gap-y-2">
      <h1 data-testid="home-greeting" class="text-title text-balance">{{ greeting }}，{{ me?.staff.name }}</h1>
      <!-- 今天的生意：一行字，数字大一档；点进营业报表。 -->
      <NuxtLink v-if="totals" to="/reports/business" class="group flex flex-wrap items-baseline gap-x-6 text-meta text-muted" data-testid="home-today">
        <span><span class="figure me-1 text-default group-hover:text-primary">{{ formatGuest(totals.guest_total) }}</span>位客</span>
        <span>营业额<span class="figure ms-2 text-default group-hover:text-primary">{{ yuan(totals.service_revenue) }}</span></span>
      </NuxtLink>
    </header>

    <HomeBand v-if="businessDate && can('booking.manage')" :date="businessDate" :day="day" class="mb-10" />

    <div class="grid gap-10 lg:has-[>aside>*]:grid-cols-[minmax(0,1fr)_20rem]">
      <div class="flex min-w-0 flex-col gap-8">
        <template v-if="can('attendance.clock') && (punchKnown || attendanceTried)">
          <div v-if="!todayClockIn" class="flex items-center gap-4 rounded-card bg-notice px-4 py-4">
            <p class="text-sm font-semibold">今天还没打卡<small class="block text-meta font-normal text-muted">上班先打卡，迟到、早退按门店的班次算</small></p>
            <UButton data-testid="home-punch" color="neutral" variant="outline" class="ms-auto shrink-0" :loading="punching" @click="punch">打卡</UButton>
          </div>
          <p v-else class="text-meta text-muted">
            <span data-testid="home-punch-time" class="tag bg-tag-gray tabular-nums">已打卡 {{ clockTime(todayClockIn) }}</span>
          </p>
        </template>
        <LoadError v-if="settingsError" title="今日安排加载失败" :hint="settingsError" @retry="retrySettings()" />
        <HomeNext
          v-if="businessDate && can('booking.manage')"
          :date="businessDate"
          :staff-id="wholeStore ? undefined : me?.staff.id"
          :day="day"
        />
      </div>

      <aside class="flex min-w-0 flex-col gap-8 empty:hidden">
        <HomeInbox />
        <HomeRevisits v-if="can('customer.view') && businessDate" :date="businessDate" />
        <HomeFloor v-if="can('queue.view') && me" :staff-id="wholeStore ? undefined : me.staff.id" :serving="day.serving.value" />
        <section
          v-if="can('queue.operate') && (rotationState === 'none' || rotationState === 'empty')"
          data-testid="home-rotation-hint"
          class="min-w-0"
        >
          <header class="mb-2 flex items-baseline gap-2">
            <h2 class="text-base font-semibold">在岗</h2>
            <NuxtLink to="/rotation" class="tap-area ms-auto inline-flex items-center text-meta text-muted hover:text-default">
              打开轮牌<UIcon name="i-lucide-chevron-right" class="size-4" aria-hidden="true" />
            </NuxtLink>
          </header>
          <EmptyState
            :title="rotationState === 'empty' ? '今天还没有人到岗' : '轮牌未开启'"
            :hint="rotationState === 'empty' ? '在轮牌页为上班员工点「到岗」' : '在轮牌页建好队列，这里会显示在岗顺序'"
          />
        </section>
        <HomeMyDay v-if="!wholeStore && can('performance.view') && me && businessDate" :date="businessDate" :staff-id="me.staff.id" />
      </aside>
    </div>
  </div>
</template>

<style scoped>
aside:has([data-testid="home-floor"]) [data-testid="home-rotation-hint"] {
  display: none;
}
</style>
