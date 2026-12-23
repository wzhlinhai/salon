<script setup lang="ts">
import type { components } from '~/utils/api'

// 门店设置的一行属性行（DESIGN.md 属性行）：左边名字和一句说明，右边现在的值、从哪天起、已安排的改动，最右「修改」。
// 搜索结果里同样的行，左边名字后面标上所在的组。
type Setting = components['schemas']['Setting']

defineProps<{ setting: Setting, editable: boolean, groupLabel?: string }>()
defineEmits<{ edit: [] }>()

const CENT_BUDGET_KEYS = new Set([
  'ai_budget_store_run_cents',
  'ai_budget_staff_run_cents',
  'ai_budget_conversation_cents',
  'ai_budget_subrun_cents'
])

const INTEGER_UNITS: Record<string, string> = {
  points_per_recharge_yuan: '元',
  card_refund_fee_percent: '%',
  void_window_minutes: '分钟',
  attendance_grace_minutes: '分钟',
  rotation_half_price_below: '元',
  booking_min_lead_minutes: '分钟',
  booking_max_days_ahead: '天',
  booking_default_minutes: '分钟',
  aftersale_window_days: '天',
  backfill_max_days: '天',
  auto_seal_days: '天',
  ai_coupon_link_wait_minutes: '分钟',
  ai_handover_remind_minutes: '分钟',
  ai_handover_manager_margin_minutes: '分钟',
  ai_handover_max_reminders: '次',
  ai_revisit_lapsed_days: '天',
  ai_revisit_card_idle_days: '天',
  ai_revisit_cooldown_days: '天',
  ai_revisit_per_staff: '人',
  ai_payroll_precheck_days: '天',
  ai_daily_cost_limit_yuan: '元',
  ai_wrap_up_margin_seconds: '秒',
  ai_delegate_hint_reads: '次',
  ai_browse_daily_pages: '页'
}

function displayValue(setting: Setting, value: unknown): string {
  if (setting.kind !== 'integer') return settingValueText(setting, value)
  const n = Number(value)
  if (!Number.isFinite(n)) return settingValueText(setting, value)
  if (CENT_BUDGET_KEYS.has(setting.key)) return n === 0 ? '0 分（不限）' : `${yuan(n / 100)}（${n} 分）`
  if (setting.key === 'payroll_auto_lock_day') return `每月 ${n} 日`
  const unit = INTEGER_UNITS[setting.key]
  if (!unit) return settingValueText(setting, value)
  if (unit === '%') return `${n}%`
  if (n === 0 && setting.key === 'ai_daily_cost_limit_yuan') return `0 ${unit}（不限）`
  return `${n} ${unit}`
}
</script>

<template>
  <div :data-setting="setting.key" class="flex flex-wrap items-start gap-x-6 gap-y-1 py-3 text-sm">
    <div class="min-w-0 flex-1 basis-full md:basis-0">
      <p :id="`setting-label-${setting.key}`" class="font-medium">
        {{ setting.label }}<span v-if="groupLabel" class="ms-2 font-normal text-meta text-muted" data-testid="setting-group-label">{{ groupLabel }}</span>
      </p>
      <p class="text-meta text-pretty text-muted">{{ setting.hint }}</p>
    </div>
    <div class="flex-1 md:w-64 md:flex-none md:text-right">
      <p class="tabular-nums" :class="setting.is_default ? 'text-muted' : 'font-medium text-default'">{{ displayValue(setting, setting.value) }}</p>
      <p class="text-meta" :class="setting.is_default ? 'text-dimmed' : 'text-muted'">{{ setting.is_default ? '系统默认' : `${setting.effective_from} 起` }}</p>
      <p v-for="u in setting.upcoming" :key="u.effective_from" class="mt-1 text-meta text-muted tabular-nums">
        <span class="tag bg-tag-yellow">已安排</span>
        {{ u.effective_from }} 起改为 {{ displayValue(setting, u.value) }}{{ u.is_default ? '（系统默认）' : '' }}
      </p>
    </div>
    <div v-if="editable" class="flex shrink-0 justify-end md:w-20">
      <UButton size="sm" color="neutral" variant="ghost" icon="i-lucide-pencil" :aria-describedby="`setting-label-${setting.key}`" @click="$emit('edit')">修改</UButton>
    </div>
  </div>
</template>
