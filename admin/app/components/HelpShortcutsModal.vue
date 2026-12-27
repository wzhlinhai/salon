<script setup lang="ts">
// 轻量级使用说明与快捷键速查（DESIGN.md 弹窗骨架）：帮助店员快速查到键盘快捷键、几件常见的事怎么办和门店常用术语。
const open = defineModel<boolean>('open', { required: true })

const shortcuts = [
  { keys: ['Ctrl / ⌘', 'K'], label: '全局搜索', detail: '搜索顾客、员工、设置和页面' },
  { keys: ['?'], label: '使用说明', detail: '任意页面，不在输入时' },
  { keys: ['Alt', 'N'], label: '收银开单', detail: '收银页' },
  { keys: ['Alt', '1–9'], label: '选择收款方式', detail: '收银页，按住 Alt 时按钮上会写数字' },
  { keys: ['[', ']'], label: '切换日期', detail: '预约页', separator: '/' },
  { keys: ['T'], label: '回到今天', detail: '预约页' }
]

const guides = [
  { term: '改约、取消、爽约', detail: '预约页点开这条预约，选「改约」或「取消预约」；「记爽约」在预约时间过后出现。' },
  { term: '派客、跳过、临时休息', detail: '今天页点员工照片，在原位展开的菜单里选。' },
  { term: '日结', detail: '收银页换到要对账的日子，在右侧填各方式的实际金额，确认日结。' },
  { term: '收款有误', detail: '收银页点开已结账的单，选「撤单」后重新收款；超过可撤时间或已封账的，按售后处理。' },
  { term: '退款', detail: '收银页点开原单，选「售后」，提交后由有权限的人审批。' },
  { term: '退卡', detail: '顾客档案里找到这张卡，在「···」里选「退卡」。' },
  { term: '补录手工单', detail: '收银页开单时勾选「补录手工单」，填原单营业日。' },
  { term: '调整提成', detail: '设置的「业绩与提成」。' }
]

const glossary = [
  { term: '盖牌', detail: '保留轮牌位置，暂不接散客；取消盖牌后恢复等待。' },
  { term: '记半轮', detail: '计半轮的服务首次仅标记，满两次排到队尾。' },
  { term: '计价卡', detail: '本单第一笔卡余额支付所用的卡，决定整单会员价和持卡折扣。' },
  { term: '保底补差', detail: '当月提成低于保底金额时补足的差额。' },
  { term: '封账', detail: '锁定该营业日及以前的账务，不可改价、撤单、补录，退款须走售后。' }
]
</script>

<template>
  <UModal v-model:open="open" title="使用说明与快捷键">
    <template #body>
      <div class="space-y-8" data-testid="help-shortcuts-modal">
        <section>
          <h3 class="mb-1 text-lead font-semibold">常用快捷键</h3>
          <dl class="row-list -mx-3 [--row-inset:12px]">
            <div v-for="item in shortcuts" :key="item.label" class="flex items-center justify-between gap-4 px-3 py-2.5 text-base">
              <dt class="min-w-0">
                <span class="font-medium text-default">{{ item.label }}</span>
                <span class="block text-meta text-muted">{{ item.detail }}</span>
              </dt>
              <dd class="flex shrink-0 items-center gap-1">
                <template v-for="(key, index) in item.keys" :key="key">
                  <span v-if="index" class="text-xs text-dimmed">{{ item.separator ?? '+' }}</span>
                  <kbd class="inline-flex min-w-6 items-center justify-center rounded-md bg-fill px-2 py-0.5 font-sans text-meta font-medium text-default">{{ key }}</kbd>
                </template>
              </dd>
            </div>
          </dl>
        </section>

        <section v-for="part in [{ title: '常见操作', items: guides }, { title: '门店术语', items: glossary }]" :key="part.title">
          <h3 class="mb-1 text-lead font-semibold">{{ part.title }}</h3>
          <dl class="row-list -mx-3 [--row-inset:12px]">
            <div v-for="item in part.items" :key="item.term" class="px-3 py-2.5 text-base">
              <dt class="font-medium text-default">{{ item.term }}</dt>
              <dd class="mt-0.5 text-meta text-pretty text-muted">{{ item.detail }}</dd>
            </div>
          </dl>
        </section>
      </div>
    </template>
  </UModal>
</template>
