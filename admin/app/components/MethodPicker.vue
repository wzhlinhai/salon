<script setup lang="ts" generic="T extends string">
// 表单里一键选一个值（DESIGN.md 表单）：收款方式、性别这类选项不多的，平铺成一排按钮，不用下拉。页面上切视图用 ViewTabs。
// 表单里长得和 URadioGroup、ViewTabs 一样，全站「两三个里挑一个」只有一种样子：选中的浅灰底，其余只有字，移上去才出浅底。
// 单选组的键盘约定：整组只占一个 Tab 位，方向键在方式间移动并选中。
// counter：收银台站着点，一排 44 高的按钮，没选的白底细边（和输入框同一条边），看得出能点；选中的加一圈墨边，一眼看清收的是哪种；
// 不用实心：一屏只留「结账」一个实心主按钮。
const props = withDefaults(defineProps<{
  items: { label: string, value: T }[]
  label?: string
  counter?: boolean
  // 按住 Alt 时在每个按钮角上写数字，照着按。
  numbered?: boolean
}>(), { label: '方式', counter: false, numbered: false })
const model = defineModel<T | undefined>()
const emit = defineEmits<{ pick: [value: T] }>()

function pick(value: T) {
  if (model.value === value) return
  model.value = value
  emit('pick', value)
}

// 整组只占一个 Tab 位：落在选中的那个上；还没选时落在第一个上。
function tabStop(value: T) {
  if (model.value === value) return 0
  return !props.items.some(x => x.value === model.value) && props.items[0]?.value === value ? 0 : -1
}

function move(event: KeyboardEvent, step: number) {
  const list = props.items
  const index = list.findIndex(m => m.value === model.value)
  // 还没选时：往后落到第一个，往前落到最后一个。
  const next = index < 0 ? list.at(step > 0 ? 0 : -1) : list[(index + step + list.length) % list.length]
  if (!next) return
  pick(next.value)
  const group = (event.currentTarget as HTMLElement).parentElement
  void nextTick(() => group?.querySelector<HTMLElement>('[aria-checked="true"]')?.focus())
}
</script>

<template>
  <!-- 收银台（counter）：四种以内等宽铺满一排（太窄时两个一排）；五六种一排三个、排两行，大按钮不挤成细条。 -->
  <div v-if="counter" class="@container w-full">
    <div role="radiogroup" :aria-label="label" :class="items.length <= 4 ? 'grid w-full grid-cols-2 gap-2 @sm:grid-flow-col @sm:auto-cols-fr @sm:grid-cols-none' : 'grid w-full grid-cols-3 gap-2'">
      <UButton
        v-for="(m, i) in items"
        :key="m.value"
        role="radio"
        :aria-checked="model === m.value"
        :tabindex="tabStop(m.value)"
        size="lg"
        color="neutral"
        variant="ghost"
        class="relative min-h-11 justify-center px-0"
        :class="model === m.value ? 'bg-white font-semibold ring-2 ring-inset ring-(--color-ink) hover:bg-white active:bg-white' : 'font-medium'"
        @click="pick(m.value)"
        @keydown.left.prevent="move($event, -1)"
        @keydown.right.prevent="move($event, 1)"
        @keydown.up.prevent="move($event, -1)"
        @keydown.down.prevent="move($event, 1)"
      >
        {{ m.label }}<span v-if="numbered && i < 9" class="absolute inset-e-3 text-meta font-normal text-muted tabular-nums" aria-hidden="true" data-testid="method-key">{{ i + 1 }}</span>
      </UButton>
    </div>
  </div>
  <!-- 表单里：和 URadioGroup 同一个样子（app.config.ts 的 radioGroup）。
       外层占满表单栏（main.css 的 .field-fill 会把直接子元素撑满），里面按内容收窄。 -->
  <div v-else class="flex">
    <div role="radiogroup" :aria-label="label" class="inline-flex max-w-full flex-wrap gap-0.5">
      <button
        v-for="m in items"
        :key="m.value"
        type="button"
        role="radio"
        :aria-checked="model === m.value"
        :tabindex="tabStop(m.value)"
        class="inline-flex min-h-8 cursor-pointer items-center justify-center rounded-full px-3 py-1 text-sm transition-colors focus-visible:outline-2 focus-visible:outline-primary"
        :class="model === m.value ? 'bg-picked text-picked-text' : 'text-muted hover:bg-hover hover:text-default'"
        @click="pick(m.value)"
        @keydown.left.prevent="move($event, -1)"
        @keydown.right.prevent="move($event, 1)"
        @keydown.up.prevent="move($event, -1)"
        @keydown.down.prevent="move($event, 1)"
      >
        {{ m.label }}
      </button>
    </div>
  </div>
</template>
