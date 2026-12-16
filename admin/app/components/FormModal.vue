<script setup lang="ts">
// 表单与确认弹窗统一骨架（DESIGN.md 详情、弹窗和提示）：UModal + space-y-5 正文 + ModalActions 按钮栏。
// blocked 非空时禁用主按钮并在左侧显示原因；需要自定义底部时用 #footer 插槽。
withDefaults(defineProps<{
  title: string
  description?: string
  ui?: Record<string, string | undefined>
  submitLabel?: string
  submitColor?: 'primary' | 'neutral' | 'error' | 'warning' | 'success'
  cancelLabel?: string
  loading?: boolean
  disabled?: boolean
  blocked?: string
  bodyClass?: string
  submitClass?: string
  submitTestid?: string
  hasBody?: boolean
}>(), {
  submitColor: 'primary',
  cancelLabel: '取消',
  bodyClass: 'space-y-5',
  hasBody: true
})

const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ submit: [], cancel: [] }>()

function onCancel() {
  emit('cancel')
  open.value = false
}
</script>

<template>
  <UModal v-model:open="open" :title="title" :description="description" :ui="ui">
    <template v-if="hasBody && $slots.default" #body>
      <div v-if="bodyClass" :class="bodyClass">
        <slot />
      </div>
      <slot v-else />
    </template>
    <template v-if="submitLabel || $slots.footer" #footer>
      <slot name="footer">
        <ModalActions :cancel-label="cancelLabel" @cancel="onCancel">
          <template v-if="$slots.leading || blocked" #leading>
            <slot name="leading">
              <span class="text-meta text-muted">{{ blocked }}</span>
            </slot>
          </template>
          <template v-if="$slots.before" #before>
            <slot name="before" />
          </template>
          <UButton :color="submitColor" :loading="loading" :disabled="disabled || !!blocked" :title="blocked || undefined" :class="submitClass" :data-testid="submitTestid" @click="emit('submit')">{{ submitLabel }}</UButton>
        </ModalActions>
      </slot>
    </template>
  </UModal>
</template>
