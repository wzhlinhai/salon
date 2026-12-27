<script setup lang="ts">
import type { components } from '~/utils/api'

type Receipt = components['schemas']['Receipt']

// 收银与售后：收款方式、撤单、售后，和小票。小票右边直接看印出来的样子，改了马上变。
const { settings, today } = useSettingsPage()
const storeName = useState('store-name', () => '')
const valueOf = (key: string) => settings.value.find(s => s.key === key)?.value
const shown = (key: string) => valueOf(key) === 'show'

const sample = computed<Receipt>(() => ({
  checkout_id: 'sample',
  store_name: storeName.value,
  header: String(valueOf('receipt_header') ?? ''),
  footer: String(valueOf('receipt_footer') ?? ''),
  paper_width: valueOf('receipt_paper_width') === '58mm' ? '58mm' : '80mm',
  show_customer_name: shown('receipt_show_customer_name'),
  show_staff: shown('receipt_show_staff'),
  show_payments: shown('receipt_show_payments'),
  show_card_balance: shown('receipt_show_card_balance'),
  business_date: today.value,
  checked_out_at: `${today.value}T15:20:00+08:00`,
  backfill: false,
  customer_name: '顾客姓名',
  total: '268.00',
  orders: [{
    id: '10286000',
    business_date: today.value,
    receivable: '268.00',
    backfill: false,
    customer_name: '顾客姓名',
    net: '268.00',
    items: [
      { item_name: '洗剪吹', price: '88.00', net: '88.00', staff_names: ['发型师'] },
      { item_name: '护理', price: '180.00', net: '180.00', staff_names: ['助理'] }
    ],
    payments: [{ method: 'card_principal', amount: '268.00', store_price: null }]
  }],
  cards: [{ card_id: '20518000', principal: '732.00', bonus: '100.00', counts: [] }]
}))
</script>

<template>
  <div>
    <SettingsHead title="收银与售后" />
    <div class="max-w-192 space-y-11">
      <SettingBlock section="cashier" block="channels" title="收款方式" />
      <SettingBlock section="cashier" block="void" title="撤单" />
      <SettingBlock section="cashier" block="aftersale" title="售后" />
    </div>
    <div class="mt-11 grid max-w-192 items-start gap-x-14 gap-y-8 min-[1800px]:max-w-none min-[1800px]:grid-cols-[48rem_auto]">
      <SettingBlock section="cashier" block="receipt" title="小票" />
      <div v-if="today" class="receipt-sample w-fit rounded-sheet bg-fill p-6" aria-hidden="true" data-testid="receipt-sample">
        <div class="perforated bg-white pb-4 text-default" :style="{ width: sample.paper_width === '58mm' ? '58mm' : '80mm' }"><ReceiptBody :receipt="sample" /></div>
      </div>
    </div>
  </div>
</template>
