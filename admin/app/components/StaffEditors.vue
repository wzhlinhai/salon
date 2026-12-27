<script setup lang="ts">
import type { components } from '~/utils/api'

// 员工的几个弹窗：新建或改档案、设置角色、登录账号，以及停用、恢复。员工名册和员工详情共用；
// 使用方经 ref 调 openProfile / openRoles / openLogin / setActive，保存成功后发 changed，由使用方重新取数。
type Staff = components['schemas']['Staff']
const emit = defineEmits<{ changed: [] }>()
const api = useApi()
const toast = useToast()
const NONE = 'none'
const NUMBER_TAKEN = '员工编号已存在'
const ACCOUNT_TAKEN = '登录账号已被使用'

const roles = ref<components['schemas']['RoleOption'][]>([])
const levels = ref<components['schemas']['Level'][]>([])
const positions = ref<components['schemas']['Position'][]>([])

// 进页面先悄悄取一次；没取到不弹提示，打开弹窗时再取，那时还不行才说。
let optionsLoaded = false

async function loadOptions(quiet = false) {
  const [r, l, p] = await Promise.all([
    api.POST('/api/ops/list_role_options', { body: {} }),
    api.POST('/api/ops/list_levels', { body: {} }),
    api.POST('/api/ops/list_positions', { body: {} })
  ])
  if (!r.data || !l.data || !p.data) {
    if (!quiet) toast.add({ title: errorText(r.error ?? l.error ?? p.error), color: 'error' })
    return
  }
  roles.value = r.data.roles
  levels.value = l.data.items
  positions.value = p.data.items
  optionsLoaded = true
}

onMounted(() => loadOptions(true))

const roleItems = computed(() => roles.value.map(r => ({ label: r.name, value: r.id })))
const optionItems = (list: (components['schemas']['Level'] | components['schemas']['Position'])[]) => [
  { label: '不设', value: NONE },
  ...list.filter(o => o.active).map(o => ({ label: o.name, value: o.id }))
]

function done(error: unknown, ok: unknown, message: string, current: () => boolean = () => true) {
  if (ok) {
    if (current()) toast.add({ title: message, color: 'success' })
    emit('changed')
    return current()
  }
  if (current()) toast.add({ title: errorText(error), color: 'error' })
  return false
}

// 新建、修改档案
const profileEditor = useModalForm()
const { open: profileOpen, saving: profileSaving } = profileEditor
const editing = ref<Staff | null>(null)
const profile = reactive({ name: '', number: '', level: NONE, position: NONE, role_ids: [] as string[], self_bookable: false, aliases: [] as string[] })

// 逐格报错：哪一格不对写在哪一格下面，光标落到第一格。
const profileForm = useTemplateRef<HTMLElement>('profileForm')
const profileCheck = useFieldErrors()
const { errors: profileErrors } = profileCheck

function openProfile(s: Staff | null) {
  if (!optionsLoaded) loadOptions()
  profileEditor.begin(() => {
    profileCheck.clear()
    editing.value = s
    Object.assign(profile, {
      name: s?.name ?? '',
      number: s?.number ?? '',
      level: s?.level?.id ?? NONE,
      position: s?.position?.id ?? NONE,
      role_ids: [],
      self_bookable: s?.self_bookable ?? false,
      aliases: [...(s?.aliases ?? [])]
    })
  })
}

function profileInvalid() {
  profileCheck.clear()
  const name = profile.name.trim()
  const number = profile.number.trim()
  if (!name) profileErrors.name = '请填写姓名'
  else if (name.length > 50) profileErrors.name = '姓名最多 50 个字'
  if (!number) profileErrors.number = '请填写编号'
  else if (number.length > 20) profileErrors.number = '编号最多 20 个字符'
  return Object.keys(profileErrors)[0]
}

async function saveProfile() {
  const invalid = profileInvalid()
  if (invalid) return profileCheck.focus(profileForm.value, invalid)
  await profileEditor.save(async (current) => {
    // 档案和别名一次保存；按下保存时的值不能借用之后重开的表单。
    const common = {
      name: profile.name.trim(),
      number: profile.number.trim(),
      level_id: profile.level === NONE ? undefined : profile.level,
      position_id: profile.position === NONE ? undefined : profile.position,
      self_bookable: profile.self_bookable,
      aliases: [...profile.aliases]
    }
    const res = editing.value
      ? await api.POST('/api/ops/update_staff', { body: { ...common, staff_id: editing.value.id } })
      : await api.POST('/api/ops/create_staff', { body: { ...common, role_ids: [...profile.role_ids] } })
    // 编号重复由后端查出来，也写在编号那一格。
    if (current() && !res.data && errorText(res.error) === NUMBER_TAKEN) {
      profileCheck.fail('number', NUMBER_TAKEN, profileForm.value)
      return
    }
    if (done(res.error, res.data, '已保存', current)) profileOpen.value = false
  })
}

// 角色
const rolesEditor = useModalForm()
const { open: rolesOpen, saving: rolesSaving } = rolesEditor
const roleTarget = ref<Staff | null>(null)
const roleSelection = ref<string[]>([])

function openRoles(s: Staff) {
  if (!optionsLoaded) loadOptions()
  rolesEditor.begin(() => {
    roleTarget.value = s
    roleSelection.value = s.roles.map(r => r.id)
  })
}

async function saveRoles() {
  await rolesEditor.save(async (current) => {
    const res = await api.POST('/api/ops/set_staff_roles', {
      body: { staff_id: roleTarget.value!.id, role_ids: roleSelection.value }
    })
    if (done(res.error, res.data, '角色已更新', current)) rolesOpen.value = false
  })
}

// 登录账号
const loginEditor = useModalForm()
const { open: loginOpen, saving: loginSaving } = loginEditor
const loginTarget = ref<Staff | null>(null)
const login = reactive({ login_account: '', password: '' })

const loginForm = useTemplateRef<HTMLElement>('loginForm')
const loginCheck = useFieldErrors()
const { errors: loginErrors } = loginCheck

function openLogin(s: Staff) {
  loginEditor.begin(() => {
    loginCheck.clear()
    loginTarget.value = s
    Object.assign(login, { login_account: s.login_account ?? '', password: '' })
  })
}

function loginInvalid() {
  loginCheck.clear()
  const account = login.login_account.trim()
  if (!account) loginErrors.account = '请填写账号'
  else if (!/^[\w.@-]{3,50}$/.test(account)) loginErrors.account = '账号须为 3 到 50 位字母、数字或 _ . @ -'
  if (!login.password) loginErrors.password = '请填写新密码'
  else if (login.password.length < 8) loginErrors.password = '密码至少 8 位'
  return Object.keys(loginErrors)[0]
}

async function saveLogin() {
  const invalid = loginInvalid()
  if (invalid) return loginCheck.focus(loginForm.value, invalid)
  await loginEditor.save(async (current) => {
    const res = await api.POST('/api/ops/set_staff_login', { body: { login_account: login.login_account.trim(), password: login.password, staff_id: loginTarget.value!.id } })
    if (current() && !res.data && errorText(res.error) === ACCOUNT_TAKEN) {
      loginCheck.fail('account', ACCOUNT_TAKEN, loginForm.value)
      return
    }
    if (done(res.error, res.data, '登录账号已设置', current)) loginOpen.value = false
  })
}

// 停用、恢复
const activeGuard = useRequestGuard()
const activeSaving = reactive<Record<string, boolean>>({})

async function setActive(s: Staff, active: boolean) {
  if (activeSaving[s.id]) return
  const current = activeGuard.hold()
  activeSaving[s.id] = true
  try {
    const path = active ? '/api/ops/reactivate_staff' : '/api/ops/deactivate_staff'
    const res = await api.POST(path, { body: { staff_id: s.id } })
    if (!current()) return
    done(res.error, res.data, active ? '已恢复' : '已停用')
  } finally {
    if (current()) activeSaving[s.id] = false
  }
}

defineExpose({ openProfile, openRoles, openLogin, setActive, activeSaving })
</script>

<template>
  <FormModal v-model:open="profileOpen" :title="editing ? '修改档案' : '新建员工'" submit-label="保存" :loading="profileSaving" @submit="saveProfile">
    <div ref="profileForm" class="grid grid-cols-2 items-start gap-4">
      <UFormField label="姓名" :error="profileErrors.name" data-field="name"><UInput v-model="profile.name" class="w-full" @update:model-value="profileCheck.clear('name')" /></UFormField>
      <UFormField label="编号" :error="profileErrors.number" data-field="number"><UInput v-model="profile.number" class="w-full" @update:model-value="profileCheck.clear('number')" /></UFormField>
    </div>
    <div class="grid grid-cols-2 gap-4">
      <UFormField label="级别"><USelect v-model="profile.level" :items="optionItems(levels)" class="w-full" /></UFormField>
      <UFormField label="主要岗位"><USelect v-model="profile.position" :items="optionItems(positions)" class="w-full" /></UFormField>
    </div>
    <AliasField v-model="profile.aliases" placeholder="例如：阿峰" />
    <USwitch v-model="profile.self_bookable" label="顾客可在小程序预约" />
    <UFormField v-if="!editing" label="角色">
      <USelectMenu v-model="profile.role_ids" :items="roleItems" value-key="value" multiple class="w-full" />
    </UFormField>
  </FormModal>

  <FormModal v-model:open="rolesOpen" :title="`设置角色：${roleTarget?.name ?? ''}`" body-class="" submit-label="保存" :loading="rolesSaving" @submit="saveRoles">
    <UFormField label="角色">
      <USelectMenu v-model="roleSelection" :items="roleItems" value-key="value" multiple class="w-full" />
    </UFormField>
  </FormModal>

  <FormModal v-model:open="loginOpen" :title="`登录账号：${loginTarget?.name ?? ''}`" submit-label="保存" :loading="loginSaving" @submit="saveLogin">
    <div ref="loginForm" class="space-y-5">
      <UFormField label="账号" :error="loginErrors.account" data-field="account"><UInput v-model="login.login_account" class="w-full" @update:model-value="loginCheck.clear('account')" /></UFormField>
      <UFormField label="新密码（至少 8 位）" :error="loginErrors.password" data-field="password"><UInput v-model="login.password" type="password" class="w-full" @update:model-value="loginCheck.clear('password')" /></UFormField>
    </div>
  </FormModal>
</template>
