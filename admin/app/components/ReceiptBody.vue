<script setup lang="ts">
import type { components } from '~/utils/api'
import { paymentLabel } from '~/utils/paymentLabels'

// 小票上印的内容：打印预览（Receipt）和设置里的小票样子共用这一份。收款方式的名字统一来自 utils/paymentLabels（#709）。
defineProps<{ receipt: components['schemas']['Receipt'] }>()
</script>

<template>
  <div class="receipt-content px-3 py-4 font-mono text-xs leading-5">
    <div v-if="receipt.backfill" data-testid="receipt-backfill" class="mb-2 text-center text-base font-semibold">补录</div>
    <div class="text-center text-base font-semibold" data-testid="receipt-header">{{ receipt.header || receipt.store_name }}</div>
    <div class="mt-1 text-center">营业日 {{ receipt.business_date }}</div>
    <div class="text-center">结账时间 {{ storeDateTimeCell(receipt.checked_out_at) }}</div>
    <div class="my-2 border-t border-dashed border-inverted" />
    <div v-for="order in receipt.orders" :key="order.id" class="mb-3" data-testid="receipt-order">
      <div v-if="order.backfill" class="text-center font-semibold">补录</div>
      <div v-if="receipt.show_customer_name && (order.customer_name || receipt.customer_name)" data-testid="receipt-customer">
        顾客 {{ order.customer_name || receipt.customer_name }}
      </div>
      <div v-for="(line, index) in order.items" :key="index" class="flex justify-between gap-2">
        <span>{{ line.item_name }}</span>
        <span>{{ line.net }}</span>
      </div>
      <div v-if="receipt.show_staff" data-testid="receipt-staff" class="mt-1 space-y-0.5">
        <div v-for="(line, index) in order.items.filter(x => x.staff_names.length)" :key="index">
          {{ line.item_name }}：{{ line.staff_names.join('、') }}
        </div>
      </div>
      <div v-if="receipt.show_payments" data-testid="receipt-payments" class="mt-1 border-t border-dashed border-inverted pt-1">
        <div v-for="(payment, index) in order.payments" :key="index" class="flex justify-between gap-2">
          <span>{{ paymentLabel(payment.method) }}{{ payment.store_price ? `（门店标价 ${payment.store_price}）` : '' }}</span>
          <span>{{ payment.amount }}</span>
        </div>
      </div>
      <div class="mt-1 flex justify-between border-t border-dashed border-inverted pt-1">
        <span>单号 {{ order.id.slice(0, 8) }}</span>
        <span>小计 {{ order.net }}</span>
      </div>
    </div>
    <div v-if="receipt.show_card_balance && receipt.cards.length" data-testid="receipt-cards" class="my-2 border-t border-dashed border-inverted pt-1">
      <div v-for="card in receipt.cards" :key="card.card_id" class="mb-1">
        <div>卡 {{ card.card_id.slice(0, 8) }}</div>
        <div class="flex justify-between"><span>本金</span><span>{{ card.principal }}</span></div>
        <div class="flex justify-between"><span>赠送金</span><span>{{ card.bonus }}</span></div>
        <div v-for="count in card.counts" :key="count.item_id" class="flex justify-between"><span>{{ count.name }}剩余</span><span>{{ count.paid }} 次 / 赠 {{ count.gift }} 次</span></div>
      </div>
    </div>
    <div class="my-2 border-t border-dashed border-inverted" />
    <div class="flex justify-between text-sm font-semibold"><span>合计</span><span data-testid="receipt-total">{{ receipt.total }}</span></div>
    <div class="mt-2 text-center" data-testid="receipt-footer">{{ receipt.footer }}</div>
  </div>
</template>
