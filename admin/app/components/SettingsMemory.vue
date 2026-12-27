<script setup lang="ts">
import type { components } from '~/utils/api'
import { coreRules, memoryFileLabel, MEMORY_KIND_LABELS, MEMORY_MAX_BYTES, MEMORY_SOURCE_LABELS, MEMORY_WRITABLE_KINDS, newNotePath, utf8Bytes } from '~/utils/aiMemory'

// AI 记忆：门店 AI 和本人的 AI 每次做事前都会读「给 AI 的规矩」（instructions.md），照着办；
// 下面是记下的笔记、进行中的事和已经告诉过的。笔记人能写能改（AI 做事时按相关性挑着看），
// 进行中的事和已经告诉过的由 AI 维护，人只能看和删（记错的删掉）。
// AI 总结的常驻规矩（core.md）由夜间整理维护，每次做事都会读；人只能看、看以前的样子和恢复。
// 门店的那套只有老板能看能改；本人的那套只有本人能看，老板也看不到别人的。
type MemoryFile = components['schemas']['MemoryFile']
type DeletedFile = components['schemas']['DeletedAIMemoryFile']
type Scope = 'store' | 'me'

const api = useApi()
const toast = useToast()
const { me } = useMe()

const owner = computed(() => !!me.value?.is_owner)
const scope = ref<Scope>('me')
const tabs = computed(() => [
  { key: 'store' as const, label: '门店' },
  { key: 'me' as const, label: '个人' }
])

const loaded = ref(false)
const loadError = ref('')
const files = ref<MemoryFile[]>([])
// 规矩：saved 是服务端现在的内容，draft 是输入框里的字。
const saved = ref('')
const draft = ref('')
// 常驻规矩的原文；没有时为空，那一节不显示。
const core = ref('')
const rules = computed(() => coreRules(core.value))
const saveAction = useGuardedAction()
const { busy: saving } = saveAction
const guard = useRequestGuard()
const filesGuard = useRequestGuard()

// 展开看的文件内容，按路径缓存；切换范围时清掉，删了文件时去掉那一条。
const contents = ref<Record<string, string>>({})
const reading = ref<Record<string, boolean>>({})
// 切到另一套时，没保存的字按范围留着，切回来接着改。
const unsaved = new Map<Scope, string>()

const noted = computed(() => files.value.filter(f => !['instructions.md', 'index.md', 'core.md'].includes(f.path)))
const SHORT = 10
const allNotes = ref(false)

function noteOrigin(file: MemoryFile) {
  if (file.path.startsWith('topics/')) return '主题页，夜间整理，'
  return file.kind ? `${MEMORY_SOURCE_LABELS[file.source] ?? file.source}，` : ''
}

const dirty = computed(() => draft.value !== saved.value)
const bytes = computed(() => utf8Bytes(draft.value))
const tooLong = computed(() => bytes.value > MEMORY_MAX_BYTES)

async function load() {
  const current = guard.next()
  const body = { scope: scope.value }
  const [list, instructions, coreFile] = await Promise.all([
    api.POST('/api/ops/list_ai_memory', { body }),
    api.POST('/api/ops/get_ai_memory_file', { body: { ...body, path: 'instructions.md' } }),
    api.POST('/api/ops/get_ai_memory_file', { body: { ...body, path: 'core.md' } })
  ])
  if (!current()) return
  if (!list.data || !instructions.data || !coreFile.data) {
    const error = errorText(list.error ?? instructions.error ?? coreFile.error)
    if (loaded.value) toast.add({ title: error, color: 'error' })
    else loadError.value = error
    return
  }
  files.value = list.data.files
  saved.value = instructions.data.content
  core.value = coreFile.data.content
  draft.value = unsaved.get(scope.value) ?? instructions.data.content
  unsaved.delete(scope.value)
  loadError.value = ''
  loaded.value = true
}

// 删了一条后只重读列表：输入框里没保存的字和别的已展开内容都不动。
// 换了范围（guard）或又删了一条（filesGuard）时，这次的结果作废；不打断正在保存或展开的请求。
async function loadFiles() {
  const scoped = guard.hold()
  const latest = filesGuard.next()
  const { data, error } = await api.POST('/api/ops/list_ai_memory', { body: { scope: scope.value } })
  if (!scoped() || !latest()) return
  if (!data) {
    toast.add({ title: errorText(error), color: 'error' })
    return
  }
  files.value = data.files
}

// 换一套：先清空，免得一瞬间把门店的规矩显示在「我的」下面；没保存的字留给那一套。
watch(scope, (_, previous) => {
  if (loaded.value && dirty.value) unsaved.set(previous, draft.value)
  loaded.value = false
  loadError.value = ''
  files.value = []
  saved.value = ''
  draft.value = ''
  core.value = ''
  contents.value = {}
  reading.value = {}
  deleted.value = undefined
  deletedError.value = ''
  deletedOpen.value = false
  void load()
})

// 老板先看门店的：改范围会由上面的 watch 去读，不再另读一次。
onMounted(() => {
  if (owner.value) scope.value = 'store'
  else void load()
})

async function save() {
  if (saving.value || !dirty.value || tooLong.value) return
  const current = guard.hold()
  await saveAction.run(async () => {
    const { data, error } = await api.POST('/api/ops/set_ai_instructions', { body: { scope: scope.value, content: draft.value } })
    if (!current()) return
    if (!data) return void toast.add({ title: errorText(error), color: 'error' })
    saved.value = data.content
    draft.value = data.content
    toast.add({ title: data.exists ? '已保存，下次运行起生效' : '已清空规则' })
  }, 'hold')
}

async function toggle(file: MemoryFile, event: Event) {
  if (!(event.target as HTMLDetailsElement).open || file.path in contents.value || reading.value[file.path]) return
  const current = guard.hold()
  reading.value[file.path] = true
  try {
    const { data, error } = await api.POST('/api/ops/get_ai_memory_file', { body: { scope: scope.value, path: file.path } })
    if (!current()) return
    if (!data) return void toast.add({ title: errorText(error), color: 'error' })
    contents.value[file.path] = data.content
  } finally {
    reading.value[file.path] = false
  }
}

// 列表上显示正文第一行；读不到时退回按文件名叫。
const fileTitle = (file: { title?: string | null, path: string }) => file.title || memoryFileLabel(file.path)
const editable = (file: MemoryFile) => file.path.startsWith('notes/')
const deletable = (file: MemoryFile) => file.path.startsWith('notes/') || file.path.startsWith('progress/')

const kindItems = MEMORY_WRITABLE_KINDS.map(value => ({ label: MEMORY_KIND_LABELS[value]!, value }))

// 写一条或改一条笔记：notePath 为空表示新写，保存时起一个文件名。
const writing = useModalForm()
const { open: writeOpen, saving: writeSaving } = writing
const notePath = ref('')
const noteKind = ref<(typeof MEMORY_WRITABLE_KINDS)[number]>('practice')
const noteDurable = ref(true)
const noteContent = ref('')
const noteBytes = computed(() => utf8Bytes(noteContent.value))
const noteTooLong = computed(() => noteBytes.value > MEMORY_MAX_BYTES)

function openNew() {
  writing.begin(() => {
    notePath.value = ''
    noteKind.value = 'practice'
    noteDurable.value = true
    noteContent.value = ''
  })
}

function openEdit(file: MemoryFile) {
  writing.begin(() => {
    notePath.value = file.path
    noteKind.value = (MEMORY_WRITABLE_KINDS as readonly string[]).includes(file.kind) ? file.kind as typeof noteKind.value : 'practice'
    noteDurable.value = file.durable
    noteContent.value = contents.value[file.path] ?? ''
  })
}

async function saveNote() {
  if (!noteContent.value.trim() || noteTooLong.value) return
  const path = notePath.value || newNotePath()
  await writing.post(
    () => api.POST('/api/ops/write_ai_memory_note', {
      body: { scope: scope.value, path, kind: noteKind.value, durable: noteDurable.value, content: noteContent.value }
    }),
    (data) => {
      contents.value[path] = data.content
      void loadFiles()
      writeOpen.value = false
      toast.add({ title: notePath.value ? '已更新' : '已保存' })
    }
  )
}

// 以前的样子（#549）：哪份文件的版本弹窗开着。
const historyOpen = ref(false)
const historyPath = ref('')
const historyTitle = ref('')

function openHistory(path: string, title: string) {
  historyPath.value = path
  historyTitle.value = title
  historyOpen.value = true
}

// 恢复成某一版后：规矩换进输入框（框里有没保存的字时只换 saved，字留着）；其余文件换掉已展开的内容，重读列表和删掉的那些。
// 已经换到另一套记忆时不动页面，那一套下次读时自然是新的。
function restored(restoredScope: Scope, path: string, content: string) {
  if (restoredScope !== scope.value) return
  if (path === 'instructions.md') {
    if (!dirty.value) draft.value = content
    saved.value = content
  } else if (path === 'core.md') {
    core.value = content
  } else {
    contents.value[path] = content
  }
  void loadFiles()
  if (deletedOpen.value) void loadDeleted()
}

// 删掉的文件：展开时才去读，还留着版本的都能找回。
const deletedOpen = ref(false)
const deleted = ref<DeletedFile[]>()
const deletedError = ref('')
const deletedGuard = useRequestGuard()

async function loadDeleted() {
  const scoped = guard.hold()
  const latest = deletedGuard.next()
  deletedError.value = ''
  const { data, error } = await api.POST('/api/ops/list_deleted_ai_memory_files', { body: { scope: scope.value } })
  if (!scoped() || !latest()) return
  if (!data) {
    if (deleted.value) toast.add({ title: errorText(error), color: 'error' })
    else deletedError.value = errorText(error)
    return
  }
  deleted.value = data.files
}

// 收起时丢掉旧列表，下次展开从骨架开始，不会先闪一下过时的内容。
function toggleDeleted(event: Event) {
  deletedOpen.value = (event.target as HTMLDetailsElement).open
  if (deletedOpen.value) {
    void loadDeleted()
  } else {
    deletedGuard.next()
    deleted.value = undefined
    deletedError.value = ''
  }
}

const deletedTitle = fileTitle

const deletion = useModalForm()
const { open: deleteOpen, saving: deleting } = deletion
const target = ref<MemoryFile>()

function askDelete(file: MemoryFile) {
  deletion.begin(() => {
    target.value = file
  })
}

async function remove() {
  const path = target.value!.path
  await deletion.post(
    () => api.POST('/api/ops/delete_ai_memory_file', { body: { scope: scope.value, path } }),
    () => {
      deleteOpen.value = false
      toast.add({ title: '已删除' })
    },
    {
      onSaved: () => {
        const { [path]: _, ...rest } = contents.value
        contents.value = rest
        void loadFiles()
        if (deletedOpen.value) void loadDeleted()
      }
    }
  )
}
</script>

<template>
  <div class="max-w-180">
    <SettingsHead title="AI 记忆">
      <ViewTabs v-if="owner" v-model="scope" :items="tabs" label="记忆范围" testid="memory-scope" />
    </SettingsHead>

    <ListSkeleton v-if="!loaded && !loadError" />
    <LoadError v-else-if="!loaded" title="AI 记忆加载失败" :hint="loadError" @retry="load()" />

    <!-- 先是写给 AI 的规则，再是它自己记下的东西。 -->
    <div v-else class="space-y-11">
      <div class="space-y-11">
        <section data-testid="memory-instructions">
          <h3 class="mb-3 flex h-7 items-center text-lead font-semibold">AI 规则</h3>
          <UTextarea
            v-model="draft"
            :rows="6"
            autoresize
            class="w-full"
            aria-label="AI 规则"
            placeholder="每行一条规则，不含手机号"
            data-testid="memory-instructions-input"
          />
          <div class="mt-2 flex items-center justify-end gap-2">
            <span v-if="tooLong" class="me-auto text-meta text-error">内容过长，请精简后保存</span>
            <UButton v-else-if="!dirty" class="me-auto" color="neutral" variant="ghost" aria-label="AI 规则历史版本" data-testid="memory-instructions-history" @click="openHistory('instructions.md', 'AI 规则')">历史版本</UButton>
            <UButton v-if="dirty" color="neutral" variant="ghost" @click="draft = saved">放弃修改</UButton>
            <UButton :disabled="!dirty || tooLong" :loading="saving" data-testid="memory-instructions-save" @click="save">保存</UButton>
          </div>
        </section>

        <section v-if="rules.length" data-testid="memory-core">
          <h3 class="text-lead font-semibold">常驻规则（AI 总结）</h3>
          <ul class="row-list mt-1 text-base text-pretty *:py-3" data-testid="memory-core-rules">
            <li v-for="(rule, i) in rules" :key="i">{{ rule }}</li>
          </ul>
          <div class="mt-2 flex">
            <UButton class="me-auto" color="neutral" variant="ghost" size="sm" aria-label="常驻规则历史版本" data-testid="memory-core-history" @click="openHistory('core.md', '常驻规则（AI 总结）')">历史版本</UButton>
          </div>
        </section>
      </div>
      <div class="space-y-11">
        <section data-testid="memory-files">
          <div class="mb-1 flex h-7 items-center justify-between gap-2">
            <h3 class="text-lead font-semibold">记忆条目</h3>
            <UButton size="sm" color="neutral" variant="ghost" data-testid="memory-note-new" @click="openNew">新建</UButton>
          </div>
          <EmptyState v-if="!noted.length" title="暂无记忆条目" />
          <ul v-else>
            <li v-for="file in allNotes ? noted : noted.slice(0, SHORT)" :key="file.path" class="group border-b border-line py-3" :data-memory-file="file.path">
              <details @toggle="toggle(file, $event)">
                <summary class="flex cursor-pointer items-center gap-x-2 text-base">
                  <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-dimmed transition-transform group-has-[details[open]]:rotate-90" aria-hidden="true" />
                  <span class="min-w-0 flex-1 truncate font-medium">{{ fileTitle(file) }}</span>
                  <span class="shrink-0 text-meta text-dimmed tabular-nums">
                    <template v-if="file.kind"><span data-testid="memory-file-kind">{{ MEMORY_KIND_LABELS[file.kind] ?? file.kind }}</span>{{ file.durable ? '' : '，临时' }}，</template>{{ noteOrigin(file) }}{{ formatStamp(file.updated_at) }}
                  </span>
                </summary>
                <div class="mt-2 ps-6">
                  <p v-if="reading[file.path]" class="text-meta text-dimmed">加载中…</p>
                  <pre v-else-if="file.path in contents" class="whitespace-pre-wrap break-words font-sans text-sm text-pretty" data-testid="memory-file-content">{{ contents[file.path] }}</pre>
                  <p v-else class="text-meta text-dimmed">加载失败，请收起后重新展开。</p>
                  <div class="mt-2 flex gap-1">
                    <template v-if="deletable(file)">
                      <UButton v-if="editable(file) && file.path in contents" size="sm" color="neutral" variant="ghost" @click="openEdit(file)">编辑</UButton>
                      <UButton size="sm" color="neutral" variant="ghost" @click="askDelete(file)">删除</UButton>
                    </template>
                    <UButton size="sm" color="neutral" variant="ghost" :aria-label="`「${fileTitle(file)}」历史版本`" @click="openHistory(file.path, fileTitle(file))">历史版本</UButton>
                  </div>
                </div>
              </details>
            </li>
          </ul>
          <ShowAll v-model="allNotes" :total="noted.length" :short="SHORT" unit="条" />
        </section>

        <section data-testid="memory-deleted">
          <details class="group" @toggle="toggleDeleted">
            <summary class="flex cursor-pointer list-none items-center gap-1 [&::-webkit-details-marker]:hidden">
              <UIcon name="i-lucide-chevron-right" class="size-4 shrink-0 text-muted transition-transform group-open:rotate-90" aria-hidden="true" />
              <h3 class="text-lead font-semibold">已删除（可恢复）</h3>
            </summary>
            <div class="mt-2">
              <ListView :loading="!deleted && !deletedError" :error="deletedError" :empty="!deleted?.length" error-title="已删除的记忆加载失败" empty-title="暂无已删除的记忆" @retry="loadDeleted()">
                <ul>
                  <li v-for="file in deleted" :key="file.path" class="flex items-center gap-2 border-b border-line py-3 text-base" :data-memory-deleted="file.path">
                    <span class="min-w-0 flex-1 truncate">{{ deletedTitle(file) }}</span>
                    <span class="shrink-0 text-meta text-dimmed tabular-nums">{{ formatStamp(file.last_changed_at) }}</span>
                    <UButton size="sm" color="neutral" variant="ghost" :aria-label="`恢复「${deletedTitle(file)}」`" @click="openHistory(file.path, deletedTitle(file))">恢复</UButton>
                  </li>
                </ul>
              </ListView>
            </div>
          </details>
        </section>
      </div>
    </div>

    <AiMemoryHistory v-model:open="historyOpen" :scope="scope" :path="historyPath" :title="historyTitle" @restored="restored" />

    <FormModal
      v-model:open="writeOpen"
      :title="notePath ? '编辑记忆' : '新建记忆'"
      :description="scope === 'store' ? '供门店 AI 参考' : '供你的 AI 参考'"
      body-class="space-y-4"
      submit-label="保存"
      submit-testid="memory-note-save"
      :loading="writeSaving"
      :disabled="!noteContent.trim() || noteTooLong"
      :blocked="noteTooLong ? '内容过长，请精简后保存' : (noteContent.trim() ? '' : '请填写内容')"
      @submit="saveNote"
    >
      <UFormField label="类型"><USelect v-model="noteKind" aria-label="类型" :items="kindItems" class="w-full" data-testid="memory-note-kind" /></UFormField>
      <UFormField label="内容" help="不写手机号，顾客写编号">
        <UTextarea v-model="noteContent" :rows="6" autoresize class="w-full" aria-label="内容" data-testid="memory-note-content" />
      </UFormField>
      <USwitch v-model="noteDurable" label="长期保留" description="关闭为临时记忆，可能被自动清理" data-testid="memory-note-durable" />
      <template v-if="noteTooLong" #leading><span class="text-meta text-error">内容过长，请精简后保存</span></template>
    </FormModal>

    <FormModal
      v-model:open="deleteOpen"
      :title="`删除「${target ? fileTitle(target) : ''}」？`"
      description="删除后可在「已删除」中恢复。"
      submit-label="删除"
      submit-color="error"
      submit-testid="memory-delete-confirm"
      :loading="deleting"
      @submit="remove"
    />
  </div>
</template>
