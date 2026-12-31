<script setup lang="ts">
import type { components } from '~/utils/api'

// 设置里的「门店」：店名、营业时间、补录和封账，最下面是顾客来源。
const api = useApi()
const toast = useToast()
const { can } = useMe()

// 门店名：顶条右边显示的就是它（app.vue 读的同一份状态）。
const storeName = useState('store-name', () => '')
const renameForm = useModalForm()
const { open: renameOpen, saving: renaming } = renameForm
const newName = ref('')

function editName() {
  renameForm.begin(() => {
    newName.value = storeName.value
  })
}

async function rename() {
  const name = newName.value.trim()
  await renameForm.post(
    () => api.POST('/api/ops/rename_store', { body: { name } }),
    (data) => {
      storeName.value = data.name
      renameOpen.value = false
      toast.add({ title: '门店名已改', color: 'success' })
    }
  )
}

// 顾客来源
const sources = ref<components['schemas']['CustomerSource'][]>([])
const SHORT = 8
const allSources = ref(false)
const sourceName = ref('')
const sourcesAction = useGuardedAction()
const sourceSaveAction = useGuardedAction()
const { busy: sourceSaving } = sourceSaveAction

async function loadSources() {
  await sourcesAction.post(
    () => api.POST('/api/ops/list_customer_sources', { body: {} }),
    (data) => {
      sources.value = data.items
    }
  )
}

// 新建等上一次回来再发，回车连按不会建出两个同名来源。
async function addSource() {
  if (sourceSaving.value) return
  await sourceSaveAction.post(
    () => api.POST('/api/ops/create_customer_source', { body: { name: sourceName.value } }),
    () => {
      sourceName.value = ''
      allSources.value = true
    }
  )
  loadSources()
}

async function saveSource(source: components['schemas']['CustomerSource']) {
  await sourceSaveAction.post(() => api.POST('/api/ops/update_customer_source', { body: source }))
  loadSources()
}

onMounted(loadSources)
</script>

<template>
  <div>
    <SettingsHead title="门店" />
    <div class="space-y-12">
      <div>
        <div data-setting="store_name" class="border-b border-line">
          <component
            :is="can('settings.manage') ? 'button' : 'div'"
            class="flex min-h-11 items-center gap-6 py-2.5 text-start text-base"
            :class="can('settings.manage') ? ['-mx-3 w-[calc(100%+24px)] rounded-md px-3', !renameOpen && 'hover:bg-row-hover'] : 'w-full'"
            :aria-expanded="can('settings.manage') ? renameOpen : undefined"
            @click="can('settings.manage') && (renameOpen ? renameOpen = false : editName())"
          >
            <span class="flex-1 font-medium">门店名</span>
            <span>{{ storeName }}</span>
            <UIcon v-if="can('settings.manage')" name="i-lucide-chevron-down" class="size-4 shrink-0 text-dimmed transition-transform" :class="renameOpen && 'rotate-180'" aria-hidden="true" />
          </component>
          <FoldBox>
            <form v-if="renameOpen" class="edit-panel mb-3" aria-label="修改门店名" @submit.prevent="rename" @keydown.esc.stop.prevent="renameOpen = false">
              <UFormField label="门店名" class="w-80"><UInput v-model="newName" :maxlength="100" class="w-full" aria-label="门店名" /></UFormField>
              <div class="flex items-center justify-end gap-2">
                <UButton size="sm" color="neutral" variant="ghost" @click="renameOpen = false">取消</UButton>
                <UButton type="submit" size="sm" :loading="renaming" :disabled="!newName.trim() || newName.trim() === storeName">保存</UButton>
              </div>
            </form>
          </FoldBox>
        </div>
        <SettingBlock section="store" block="hours" />
      </div>
      <SettingBlock section="store" block="books" title="补录与封账" />
      <SettingBlock section="store" block="other" title="其他" />
      <section data-setting="customer_sources">
        <h3 class="mb-1 text-lead font-semibold">顾客来源</h3>
        <div v-for="source in allSources ? sources : sources.slice(0, SHORT)" :key="source.id" class="flex min-h-11 items-center gap-6 border-b border-line last-of-type:border-0 text-base">
          <template v-if="can('settings.manage')">
            <UInput v-model="source.name" variant="none" :aria-label="`顾客来源 ${source.name}`" class="min-w-0 flex-1" :ui="{ base: `px-0 text-base! font-medium ${source.active ? '' : 'text-dimmed'}` }" @change="saveSource(source)" />
            <USwitch v-model="source.active" :aria-label="`${source.name}启用`" @update:model-value="saveSource(source)" />
          </template>
          <span v-else class="font-medium" :class="!source.active && 'text-dimmed'">{{ source.name }}{{ source.active ? '' : '，停用' }}</span>
        </div>
        <ShowAll v-model="allSources" :total="sources.length" :short="SHORT" unit="个" />
        <form v-if="can('settings.manage')" class="mt-3 flex items-center gap-2" @submit.prevent="addSource">
          <UInput v-model="sourceName" aria-label="新顾客来源" placeholder="新顾客来源" class="w-56" />
          <UButton v-if="sourceName || sourceSaving" type="submit" color="neutral" variant="ghost" :loading="sourceSaving">添加</UButton>
        </form>
      </section>
    </div>
  </div>
</template>
