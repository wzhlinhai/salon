<script setup lang="ts">
// 轻量级使用说明与快捷键速查（DESIGN.md 弹窗骨架）：帮助店员快速上手键盘快捷键和门店常用术语。
const open = defineModel<boolean>('open', { required: true })

const shortcuts = [
  { keys: ['Ctrl / ⌘', 'K'], label: '全局搜索', detail: '找顾客、员工、设置、页面，或直接问 AI' },
  { keys: ['Alt', 'N'], label: '收银开单', detail: '在收银页快速打开开单弹窗' },
  { keys: ['[', ']'], label: '切换日期', detail: '在预约页切到前一天或后一天', separator: '/' },
  { keys: ['T'], label: '回到今天', detail: '在预约页跳回当前营业日' }
]

const glossary = [
  { term: '盖牌', detail: '员工保留轮牌队列位置但暂时不接散客，取消盖牌后恢复等待。' },
  { term: '记半轮', detail: '一次小项目只算半轮，首次仅做标记不挪位，满两次半轮才排到队尾。' },
  { term: '计价卡', detail: '单上第一笔卡余额支付所用的卡，整单会员价和持卡折扣都按它算。' },
  { term: '保底补差', detail: '保底计薪员工当月提成低于保底金额时，系统自动补足的差额。' },
  { term: '封账', detail: '营业日过完几天后自动锁住当天及之前的账务，不能再改价、撤单或补录，退款需走售后。' }
]
</script>

<template>
  <UModal v-model:open="open" title="使用说明与快捷键" description="工作台快捷键与门店术语速查">
    <template #body>
      <div class="space-y-6" data-testid="help-shortcuts-modal">
        <section>
          <h3 class="mb-2 text-sm font-semibold text-default">常用快捷键</h3>
          <dl class="divide-y divide-default border-y border-default">
            <div v-for="item in shortcuts" :key="item.label" class="flex items-center justify-between gap-4 py-2 text-sm">
              <dt class="min-w-0">
                <span class="font-medium text-default">{{ item.label }}</span>
                <span class="block text-meta text-muted">{{ item.detail }}</span>
              </dt>
              <dd class="flex shrink-0 items-center gap-1">
                <template v-for="(key, index) in item.keys" :key="key">
                  <span v-if="index" class="text-xs text-dimmed">{{ item.separator ?? '+' }}</span>
                  <kbd class="inline-flex min-w-6 items-center justify-center rounded-md bg-elevated px-2 py-0.5 font-mono text-xs font-medium text-default shadow-line">{{ key }}</kbd>
                </template>
              </dd>
            </div>
          </dl>
        </section>

        <section>
          <h3 class="mb-2 text-sm font-semibold text-default">门店术语</h3>
          <dl class="divide-y divide-default border-y border-default">
            <div v-for="item in glossary" :key="item.term" class="py-2 text-sm">
              <dt class="font-medium text-default">{{ item.term }}</dt>
              <dd class="mt-0.5 text-meta text-pretty text-muted">{{ item.detail }}</dd>
            </div>
          </dl>
        </section>
      </div>
    </template>
  </UModal>
</template>
