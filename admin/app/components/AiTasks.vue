<script setup lang="ts">
import { taskMeta, type StaffTask } from '~/utils/aiTasks'

// AI 面板标题栏的「定时任务」：本人让 AI 到点办的事。新建在对话里说（「每天 9 点报昨天的营业额」），
// 这里只看下次什么时候办、暂停、删除，点名字打开它的对话看结果。
const api = useApi()
const toast = useToast()
const { me } = useMe()
const { showConversation } = useAiChat()
const list = useGuardedAction()
const change = useGuardedAction()
const { busy: loading } = list
const { busy: changing } = change

const open = ref(false)
const tasks = ref<StaffTask[]>([])
const loadError = ref('')
// 删除不能恢复：先在这一行上问一句，再点才删。
const removing = ref('')

async function load() {
  loadError.value = ''
  await list.run(async (current) => {
    try {
      const { data, error } = await api.POST('/api/ops/list_my_ai_tasks', { body: {} })
      if (!current()) return
      if (data) tasks.value = data.tasks
      else loadError.value = errorText(error)
    } catch (error) {
      if (current()) loadError.value = errorText(error)
    }
  })
}

watch(open, (value) => {
  removing.value = ''
  if (value) void load()
  else list.invalidate()
})

// 换人登录：上一个人的任务不留。
watch(() => me.value?.staff.id, () => {
  open.value = false
  tasks.value = []
})

async function setPaused(task: StaffTask, paused: boolean) {
  await change.post(
    () => api.POST('/api/ops/set_my_ai_task_paused', { body: { id: task.id, paused } }),
    async () => {
      toast.add({ title: paused ? '已暂停' : '已恢复', color: 'success' })
      await load()
    }
  )
}

async function remove(task: StaffTask) {
  await change.post(
    () => api.POST('/api/ops/delete_my_ai_task', { body: { id: task.id } }),
    async () => {
      removing.value = ''
      toast.add({ title: '已删除', color: 'success' })
      await load()
    }
  )
}

function show(task: StaffTask) {
  if (!task.conversation_id) return
  open.value = false
  void showConversation(task.conversation_id)
}
</script>

<template>
  <UPopover v-model:open="open" :content="{ align: 'end', sideOffset: 4 }">
    <UButton color="neutral" variant="ghost" size="sm" icon="i-lucide-alarm-clock" aria-label="定时任务" title="定时任务" data-testid="ai-tasks-open" />
    <template #content>
      <div class="w-96 max-w-[calc(100vw-2rem)] p-2 text-sm" data-testid="ai-tasks">
        <p class="px-2 pt-2 pb-1 text-xs text-muted">定时任务</p>
        <div class="max-h-96 overflow-y-auto" :class="loadError && !tasks.length && 'px-2'">
          <ListView
            :loading="loading && !tasks.length"
            :rows="2"
            :error="loadError"
            error-title="定时任务加载失败"
            :empty="!tasks.length"
            empty-title="暂无定时任务"
            empty-hint="在对话里新建，例如「每天 9 点报昨天的营业额」"
            empty-class="px-2"
            @retry="load()"
          >
            <ul>
              <li v-for="task in tasks" :key="task.id" class="rounded-md hover:bg-hover" data-testid="ai-task">
                <div v-if="removing === task.id" class="flex min-h-11 items-center gap-2 px-2 py-2">
                  <span class="min-w-0 flex-1 text-pretty">删除「{{ task.title }}」？</span>
                  <UButton color="neutral" variant="ghost" size="sm" @click="removing = ''">取消</UButton>
                  <UButton color="error" variant="solid" size="sm" :loading="changing" data-testid="ai-task-delete-confirm" @click="remove(task)">删除</UButton>
                </div>
                <div v-else class="flex items-center gap-1">
                  <component :is="task.conversation_id ? 'button' : 'div'" :type="task.conversation_id ? 'button' : undefined" class="min-w-0 flex-1 rounded-md px-2 py-2 text-start focus-visible:outline-2 focus-visible:outline-primary" :title="task.prompt" @click="show(task)">
                    <span class="block truncate" :class="task.status === 'active' ? 'text-default' : 'text-muted'">{{ task.title }}</span>
                    <span class="block text-xs text-muted tabular-nums">{{ taskMeta(task) }}</span>
                  </component>
                  <UButton
                    v-if="task.status !== 'done'"
                    color="neutral"
                    variant="ghost"
                    size="xs"
                    :icon="task.status === 'paused' ? 'i-lucide-play' : 'i-lucide-pause'"
                    :aria-label="task.status === 'paused' ? '恢复' : '暂停'"
                    :title="task.status === 'paused' ? '恢复' : '暂停'"
                    :disabled="changing"
                    data-testid="ai-task-pause"
                    @click="setPaused(task, task.status !== 'paused')"
                  />
                  <UButton color="neutral" variant="ghost" size="xs" icon="i-lucide-trash-2" aria-label="删除" title="删除" data-testid="ai-task-delete" @click="removing = task.id" />
                </div>
              </li>
            </ul>
          </ListView>
        </div>
      </div>
    </template>
  </UPopover>
</template>
