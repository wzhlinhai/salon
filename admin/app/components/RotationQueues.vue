<script setup lang="ts">
import type { MoreAction } from '~/components/MoreMenu.vue'
import type { components } from '~/utils/api'
import { isImeKey } from '~/utils/ime'

// 设置「轮牌」组里的队列：建队列、排成员和默认顺序、改名、停用。今天谁在岗、轮到谁在「今天」的照片墙。
type Queue = components['schemas']['Queue']
const props = defineProps<{ halfByItem: boolean }>()

const api = useApi()
const toast = useToast()
const { can } = useMe()
const canOperate = can('queue.operate')
const queues = ref<Queue[]>([])
const loadAction = useGuardedAction()
const { busy: loading } = loadAction
const loaded = ref(false)
const failed = ref('')
const sorted = computed(() => queues.value.toSorted((a, b) => Number(b.active) - Number(a.active)))
const memberNames = (queue: Queue) => queue.members.toSorted((a, b) => a.sort_order - b.sort_order).map(m => m.staff.name).join('、')

async function load() {
  if (!can('queue.view')) return
  failed.value = ''
  await loadAction.run(async (current) => {
    const { data, error } = await api.POST('/api/ops/list_rotation_queues', { body: {} })
    if (!current()) return
    if (!data) {
      failed.value = errorText(error)
      return
    }
    queues.value = data.entries
    loaded.value = true
  })
}

onMounted(load)

const members = useTemplateRef('members')
const halfItems = useTemplateRef('halfItems')

const nameModal = useModalForm()
const { open: nameOpen, saving: nameSaving } = nameModal
const nameForm = reactive({ id: '', name: '' })

function askName(queue: Queue | null) {
  nameModal.begin(() => {
    nameForm.id = queue?.id ?? ''
    nameForm.name = queue?.name ?? ''
  })
}

async function submitName() {
  const name = nameForm.name.trim()
  const id = nameForm.id
  if (!name) return
  await nameModal.post(
    () => id ? api.POST('/api/ops/update_rotation_queue', { body: { id, name } }) : api.POST('/api/ops/create_rotation_queue', { body: { name } }),
    async (data) => {
      toast.add({ title: id ? '已改名' : `已新建「${data.name}」，请选择成员`, color: 'success' })
      nameOpen.value = false
      await load()
      if (!id) members.value?.start(data)
    }
  )
}

const activeAction = useGuardedAction()
const { busy: activeSaving } = activeAction
const stopping = ref<Queue | null>(null)
const stopOpen = computed({
  get: () => !!stopping.value,
  set: (value) => {
    if (!value) stopping.value = null
  }
})

async function setActive(queue: Queue, active: boolean) {
  if (activeSaving.value) return
  await activeAction.post(
    () => api.POST('/api/ops/update_rotation_queue', { body: { id: queue.id, active } }),
    async () => {
      toast.add({ title: active ? `已启用「${queue.name}」` : `已停用「${queue.name}」`, color: 'success' })
      stopping.value = null
      await load()
    }
  )
}

const actions = (queue: Queue): MoreAction[] => [
  { label: '改名', run: () => askName(queue) },
  { label: '停用队列', danger: true, run: () => {
    stopping.value = queue
  } }
]
</script>

<template>
  <section v-if="can('queue.view')" data-testid="rotation-queues">
    <SettingsHead title="轮牌">
      <UButton v-if="canOperate && props.halfByItem" color="neutral" variant="ghost" @click="halfItems?.start()">记半轮的项目</UButton>
      <PrimaryAction v-if="canOperate"><UButton @click="askName(null)">新建队列</UButton></PrimaryAction>
    </SettingsHead>
    <LoadError v-if="failed && !loaded" title="轮牌队列加载失败" :hint="failed" @retry="load()" />
    <ListSkeleton v-else-if="loading && !loaded" :rows="2" />
    <BoxSection v-else-if="loaded && !queues.length" rows><EmptyState title="暂无轮牌队列" /></BoxSection>
    <BoxSection v-else rows>
      <ul>
        <li v-for="queue in sorted" :key="queue.id" class="flex items-start gap-4 border-b border-line last:border-0 py-2.5 text-base" :data-queue="queue.name">
          <div class="min-w-0 flex-1" :class="!queue.active && 'text-dimmed'">
            <p class="font-medium">{{ queue.name }}<span v-if="!queue.active" class="ms-2 text-meta font-normal">已停用</span></p>
            <p class="mt-0.5 text-meta text-dimmed wrap-anywhere">{{ queue.members.length ? memberNames(queue) : '未选择成员' }}</p>
          </div>
          <template v-if="canOperate">
            <UButton v-if="queue.active" size="sm" color="neutral" variant="ghost" :aria-label="`${queue.name}的成员和顺序`" @click="members?.start(queue)">成员和顺序</UButton>
            <MoreMenu v-if="queue.active" :items="actions(queue)" :aria-label="`${queue.name}的操作`" />
            <UButton v-else size="sm" color="neutral" variant="ghost" :loading="activeSaving" @click="setActive(queue, true)">启用</UButton>
          </template>
        </li>
      </ul>
    </BoxSection>

    <FormModal v-model:open="nameOpen" :title="nameForm.id ? '队列改名' : '新建轮牌队列'" body-class="" :submit-label="nameForm.id ? '保存' : '新建'" :loading="nameSaving" :blocked="nameForm.name.trim() ? '' : '请填写名称'" @submit="submitName">
      <UFormField label="名称" required>
        <UInput v-model="nameForm.name" maxlength="20" placeholder="例如：剪发牌" class="w-full" @keydown.enter="!isImeKey($event) && submitName()" />
      </UFormField>
    </FormModal>
    <FormModal v-model:open="stopOpen" :title="`停用「${stopping?.name ?? ''}」？`" description="停用后不再显示，记录保留，可重新启用。" submit-label="停用" submit-color="error" :loading="activeSaving" @submit="stopping && setActive(stopping, false)" />
    <RotationMembersModal ref="members" @saved="load" />
    <RotationHalfItemsModal ref="halfItems" />
  </section>
</template>
