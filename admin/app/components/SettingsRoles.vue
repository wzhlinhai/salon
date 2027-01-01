<script setup lang="ts">
import type { components } from '~/utils/api'
import { RED_LINES, groupPermissions, limitText, roleSentence } from '~/utils/roles'

// 角色与权限：先是最要盯的三类事谁能做，再是每个角色一行，点开原地改；对照表收在最下面。

type Role = components['schemas']['Role']
type Def = components['schemas']['Def']
const api = useApi()
const { can } = useMe()

const roles = ref<Role[]>([])
const catalogue = ref<Def[]>([])
// 每个角色有几位在职员工；没有「员工管理」权限读不到员工，就不显示人数。
const staffCount = ref<Record<string, number> | null>(null)

// 一次都没读到过时原地给「重试」，别只弹提示留一片空白；已经有角色（刷新失败）时弹提示就够（usePageLoad）。
// 员工人数是补充信息：没权限不取，取不到也不提示（当作这次不取）。
const { loading, error: loadError, load } = usePageLoad({
  keep: { name: 'settings-roles', refs: { roles, catalogue, staffCount } },
  fetch: () => [
    api.POST('/api/ops/list_roles', { body: {} }),
    api.POST('/api/ops/list_permissions', { body: {} }),
    staffForCount()
  ],
  apply: ([r, p, s]) => {
    roles.value = r.data!.roles
    catalogue.value = p.data!.permissions
    if (s?.data) applyStaffCount(s.data.staff)
  },
  hasData: () => roles.value.length > 0
})

// 写在 fetch 外面：放进数组里，.then 的返回会被推成 Fetched，data 的类型就丢了。
function staffForCount() {
  if (!can('staff.manage')) return null
  return api.POST('/api/ops/list_staff', { body: {} }).then(r => r.data ? r : null)
}

function applyStaffCount(staff: components['schemas']['Staff'][]) {
  const count: Record<string, number> = {}
  for (const st of staff) {
    if (st.deactivated_at) continue
    for (const role of st.roles) count[role.id] = (count[role.id] ?? 0) + 1
  }
  staffCount.value = count
}

onMounted(load)

const groups = computed(() => groupPermissions(catalogue.value))
const owner = computed(() => roles.value.find(r => r.is_owner))
// 老板全开、不能改，不占一列，收成表上方一行；表里只比能改的角色。
const columns = computed(() => roles.value.filter(r => !r.is_owner))
const grantOf = (role: Role, name: string) => role.permissions.find(p => p.permission === name)

// 视图：全部权限 / 只看有差别的；点红线时只看那条红线的几项。
type View = 'all' | 'diff' | 'line'
const view = ref<View>('all')
const redLine = ref('')

function differs(name: string) {
  const cells = columns.value.map((r) => {
    const g = grantOf(r, name)
    return g ? limitText(g) || '●' : ''
  })
  return new Set(cells).size > 1
}

const diffCount = computed(() => catalogue.value.filter(d => differs(d.name)).length)
const shownGroups = computed(() => {
  const line = RED_LINES.find(l => l.key === redLine.value)
  const keep = (d: Def) => view.value === 'line' && line ? line.permissions.includes(d.name) : view.value === 'diff' ? differs(d.name) : true
  return groups.value.map(g => ({ ...g, defs: g.defs.filter(keep) })).filter(g => g.defs.length)
})
watch(view, (v) => {
  if (v !== 'line') redLine.value = ''
})
const viewItems = computed(() => {
  const items: { key: View, label: string, count: number }[] = [{ key: 'all', label: '全部权限', count: catalogue.value.length }, { key: 'diff', label: '仅显示差异', count: diffCount.value }]
  const line = RED_LINES.find(l => l.key === redLine.value)
  if (line) items.push({ key: 'line', label: `仅${line.label}`, count: line.permissions.length })
  return items
})
const redLines = computed(() => RED_LINES.map(l => ({
  ...l,
  holders: columns.value.filter(r => l.permissions.some(p => grantOf(r, p))).map(r => r.name)
})))

const showMatrix = ref(false)

function toggleRedLine(key: string) {
  if (redLine.value === key) {
    view.value = 'all'
    return
  }
  redLine.value = key
  view.value = 'line'
  showMatrix.value = true
}

// 正在改哪个角色：'' 没有，'new' 新建，其余是角色 id。一次只展开一个。
const editing = ref('')
const focus = ref('')

function openEditor(id: string, permission = '') {
  editing.value = editing.value === id && !permission ? '' : id
  focus.value = permission
}

// 删角色先确认（危险确认）：入口在展开的编辑里，平时页面上不放删除。
const removeAction = useGuardedAction()
const { key: removingId } = removeAction
const removeTarget = ref<Role | null>(null)
const removeOpen = ref(false)

function askRemove(role: Role) {
  removeTarget.value = role
  removeOpen.value = true
}

// 删成了关弹窗；没删成（出错、换了人）弹窗留着，可以直接再点一次。
async function confirmRemove() {
  const role = removeTarget.value
  if (!role || removingId.value === role.id) return
  await removeAction.post(
    () => api.POST('/api/ops/delete_role', { body: { role_id: role.id } }),
    () => {
      load()
      removeOpen.value = false
      if (editing.value === role.id) editing.value = ''
    },
    { mode: 'hold', key: role.id, onError: () => load() }
  )
}
</script>

<template>
  <div>
    <SettingsHead title="角色与权限">
      <PrimaryAction><UButton :disabled="!catalogue.length" @click="openEditor('new')">新建角色</UButton></PrimaryAction>
    </SettingsHead>

    <LoadError v-if="loadError && !roles.length" title="角色加载失败" :hint="loadError" @retry="load()" />
    <ListSkeleton v-else-if="loading && !catalogue.length" :rows="5" />
    <div v-else-if="catalogue.length" class="space-y-6">
      <!-- 最要盯的三类事：写出除老板以外谁能做；点一条，下面的对照表只留那几项。 -->
      <div class="grid gap-x-10 gap-y-6 rounded-card bg-side px-5 py-4 sm:grid-cols-3" data-testid="red-lines">
        <button v-for="l in redLines" :key="l.key" type="button" class="group/line text-start" :aria-pressed="redLine === l.key" :data-line="l.key" @click="toggleRedLine(l.key)">
          <span class="block text-base font-semibold">{{ l.label }}</span>
          <span class="block text-meta text-dimmed">{{ l.hint }}</span>
          <span class="mt-1.5 block text-base underline-offset-4" :class="[!l.holders.length && 'text-dimmed', redLine === l.key ? 'underline decoration-2' : 'group-hover/line:underline group-hover/line:decoration-1']">{{ l.holders.length ? l.holders.join('、') : '仅老板' }}</span>
        </button>
      </div>

      <BoxSection rows aria-label="角色">
        <FoldBox>
          <RoleEditor v-if="editing === 'new'" :role="null" :groups="groups" :changed="load" class="my-3" @close="editing = ''" />
        </FoldBox>
        <div v-if="owner" class="flex min-h-11 items-center gap-6 border-b border-line text-base">
          <span class="w-40 font-medium">{{ owner.name }}</span><span class="flex-1 text-muted">拥有全部权限</span>
        </div>
        <div v-for="r in columns" :key="r.id" class="border-b border-line last:border-0" :data-role="r.name">
          <button type="button" class="-mx-3 flex min-h-11 w-[calc(100%+24px)] items-center gap-6 px-3 py-2.5 text-start text-base hover:bg-row-hover" :aria-expanded="editing === r.id" :aria-label="`编辑角色${r.name}`" @click="openEditor(r.id)">
            <span class="flex w-40 shrink-0 items-baseline gap-2"><span class="truncate font-medium">{{ r.name }}</span><span v-if="staffCount" class="shrink-0 text-sm text-dimmed tabular-nums">{{ staffCount[r.id] ?? 0 }} 人</span></span>
            <span class="min-w-0 flex-1 truncate text-muted">{{ roleSentence(r.permissions, groups) }}</span>
            <UIcon name="i-lucide-chevron-down" class="size-4 shrink-0 text-dimmed transition-transform" :class="editing === r.id && 'rotate-180'" aria-hidden="true" />
          </button>
          <FoldBox>
            <RoleEditor v-if="editing === r.id" :role="r" :groups="groups" :focus="focus" :changed="load" class="mb-3" @close="editing = ''" @remove="askRemove(r)" />
          </FoldBox>
        </div>
      </BoxSection>

      <section>
        <button type="button" class="unfold" :aria-expanded="showMatrix" data-testid="matrix-toggle" @click="showMatrix = !showMatrix">{{ showMatrix ? '收起权限对照表' : '权限对照表' }}</button>
        <FoldBox>
          <div v-if="showMatrix" class="pt-3">
            <ViewTabs v-model="view" label="权限范围" :items="viewItems" />
            <div class="overflow-x-auto">
              <table class="w-full border-collapse text-base" data-testid="role-matrix">
                <thead>
                  <tr class="border-b border-line">
                    <th scope="col" class="sticky left-0 z-10 w-[36%] min-w-40 bg-page py-2 pe-3 text-start align-bottom text-meta font-normal text-muted">权限</th>
                    <th v-for="r in columns" :key="r.id" scope="col" class="min-w-24 px-1 pb-2 align-bottom font-normal">
                      <span class="mx-auto block max-w-28 truncate text-center text-base font-medium">{{ r.name }}</span>
                    </th>
                  </tr>
                </thead>
                <tbody v-for="g in shownGroups" :key="g.key">
                  <tr>
                    <td class="sticky left-0 bg-page pt-6 pb-2 pe-3">
                      <span class="text-base font-semibold">{{ g.label }}</span>
                    </td>
                    <td v-for="r in columns" :key="r.id" class="pt-6 pb-2 text-center text-meta tabular-nums text-muted">
                      {{ g.defs.filter(d => grantOf(r, d.name)).length }}/{{ g.defs.length }}
                    </td>
                  </tr>
                  <tr v-for="d in g.defs" :key="d.name" class="row-hover border-b border-line" :data-perm-row="d.name">
                    <th scope="row" class="sticky left-0 bg-page py-2 pe-3 text-start font-normal">{{ d.label }}</th>
                    <td v-for="r in columns" :key="r.id" class="p-0 text-center">
                      <button
                        type="button"
                        class="grid h-11 w-full place-items-center hover:bg-row-hover"
                        :aria-label="`${r.name}：${d.label}${grantOf(r, d.name) ? (limitText(grantOf(r, d.name)!) ? `，限${limitText(grantOf(r, d.name)!)}` : '，允许') : '，不允许'}`"
                        @click="openEditor(r.id, d.name)"
                      >
                        <template v-if="grantOf(r, d.name)">
                          <span v-if="limitText(grantOf(r, d.name)!)" class="text-sm whitespace-nowrap text-muted">{{ limitText(grantOf(r, d.name)!) }}</span>
                          <UIcon v-else name="i-lucide-check" class="size-4" aria-hidden="true" />
                        </template>
                      </button>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </FoldBox>
      </section>
    </div>

    <FormModal v-model:open="removeOpen" :title="`删除角色「${removeTarget?.name ?? ''}」？`" body-class="" cancel-label="取消" submit-label="删除角色" submit-color="error" :loading="!!removeTarget && removingId === removeTarget.id" @submit="confirmRemove">
      <p class="text-sm">删除后：</p>
      <ul class="mt-2 list-disc space-y-1 ps-5 text-sm text-muted">
        <li>持有该角色的员工失去 {{ removeTarget?.permissions.length ?? 0 }} 项权限，其他角色不受影响</li>
        <li>员工资料、账号和历史记录保留</li>
      </ul>
      <template #leading>
        <span class="text-meta text-muted">删除后不可恢复</span>
      </template>
    </FormModal>
  </div>
</template>
