import { api, apiLogin, cash, hire, owner, uniquePhone, uniqueSuffix } from '../helpers'

type NamedId = { id: string, name: string }
type ItemSeed = NamedId & { price: string }
type OrderSeed = { id: string, net: string }
type CreateItemOptions = {
  name: string
  price?: string
  positionId?: string
  required?: boolean
  positions?: { position_id: string, required: boolean }[]
  discountable?: boolean
  labor_fee_amount?: string | null
  labor_fee_percent?: number | null
  level_prices?: object[]
  kind?: string
  duration_minutes?: number
  bookable?: boolean
  member_prices?: object[]
  category_id?: string
}

export function ownerToken(): Promise<string> {
  return apiLogin(owner.account, owner.password)
}

export async function getBusinessDate(token: string): Promise<string> {
  return (await api<{ business_date: string }>(token, 'get_settings', {})).business_date
}

export function createPosition(token: string, name: string): Promise<NamedId> {
  return api<NamedId>(token, 'create_position', { name })
}

export function createStaff(token: string, name: string, number: string, roleIds: string[] = []): Promise<NamedId> {
  return api<NamedId>(token, 'create_staff', { name, number, role_ids: roleIds })
}

export async function createRoleUser(token: string, name: string, accountPrefix: string, suffix: string, permissions: object[]) {
  const role = await api<{ id: string }>(token, 'create_role', { name, permissions })
  const staff = await createStaff(token, name, suffix, [role.id])
  const account = `${accountPrefix}-${suffix}`
  const password = `password-${suffix}`
  await api(token, 'set_staff_login', { staff_id: staff.id, login_account: account, password })
  return { ...staff, account, password }
}

export function createItem(token: string, opts: CreateItemOptions): Promise<ItemSeed> {
  const { positionId, required = true, ...rest } = opts
  const positions = rest.positions ?? (positionId ? [{ position_id: positionId, required }] : [])
  return api<ItemSeed>(token, 'create_item', {
    price: '88.00', discountable: true, labor_fee_amount: null, labor_fee_percent: null, level_prices: [], ...rest, positions
  })
}

export async function createCustomer(token: string, name?: string, extra: Record<string, unknown> = {}): Promise<NamedId & { phone?: string | null }> {
  return (await api<{ customer: NamedId & { phone?: string | null } }>(token, 'create_customer', name !== undefined ? { name, ...extra } : extra)).customer
}

export function createCardType(token: string, opts: Record<string, unknown> & { name: string }): Promise<NamedId> {
  return api<NamedId>(token, 'create_card_type', { kind: 'stored_value', validity_kind: 'none', ...opts })
}

export function openCard(token: string, opts: Record<string, unknown> & { customer_id: string, card_type_id: string, sales_staff_ids: string[] }): Promise<{ id: string }> {
  const principal = (opts.principal as string | undefined) ?? '100.00'
  return api<{ id: string }>(token, 'open_card', { principal, bonus: '0.00', payments: cash(principal), ...opts })
}

export async function seedValueCard(token: string, opts: {
  name: string
  customerId: string
  staffId: string
  principal?: string
  bonus?: string
  payments?: object[]
  cardTypeExtra?: Record<string, unknown>
  openExtra?: Record<string, unknown>
}) {
  const cardType = await createCardType(token, { name: opts.name, ...opts.cardTypeExtra })
  const principal = opts.principal ?? '100.00'
  const card = await openCard(token, {
    customer_id: opts.customerId, card_type_id: cardType.id, principal, bonus: opts.bonus ?? '0.00',
    sales_staff_ids: [opts.staffId], payments: opts.payments ?? cash(principal), ...opts.openExtra
  })
  return { cardType, card }
}

export async function seedCountCard(token: string, opts: {
  name: string
  customerId: string
  staffId: string
  itemId: string
  paidCount?: number
  giftCount?: number
  unitPrice?: string
  amount?: string
  cardTypeExtra?: Record<string, unknown>
}) {
  const paidCount = opts.paidCount ?? 2
  const unitPrice = opts.unitPrice ?? '88.00'
  const amount = opts.amount ?? (paidCount * Number(unitPrice)).toFixed(2)
  const cardType = await createCardType(token, {
    name: opts.name, kind: 'count',
    items: [{ item_id: opts.itemId, paid_count: paidCount, gift_count: opts.giftCount ?? 0, unit_price: unitPrice }],
    ...opts.cardTypeExtra
  })
  const card = await openCard(token, {
    customer_id: opts.customerId, card_type_id: cardType.id, principal: '0.00', bonus: '0.00',
    sales_staff_ids: [opts.staffId], payments: cash(amount)
  })
  return { cardType, card }
}

export function openOrder<T = OrderSeed>(token: string, opts: {
  customerId: string
  gender?: 'male' | 'female'
  designated?: boolean
  itemId?: string
  staffId?: string
  items?: object[]
  paper_date?: string
}): Promise<T> {
  const items = opts.items ?? [{ item_id: opts.itemId, staff: [{ slot: 1, staff_id: opts.staffId }] }]
  return api<T>(token, 'open_order', {
    customer_id: opts.customerId, gender: opts.gender ?? 'female', designated: opts.designated ?? false, items,
    ...(opts.paper_date ? { paper_date: opts.paper_date } : {})
  })
}

export function checkoutOrder(token: string, orderId: string, payments: object[]) {
  return api(token, 'checkout_orders', { orders: [{ order_id: orderId, payments }] })
}

export async function seedServiceItem(token: string, prefix: string, opts: {
  suffix?: string
  price?: string
  required?: boolean
  roleName?: string
  itemExtra?: Partial<CreateItemOptions>
} = {}) {
  const suffix = opts.suffix ?? uniqueSuffix()
  const position = await createPosition(token, `${prefix}岗位${suffix}`)
  const staff = await hire(opts.roleName ?? '发型师')
  const item = await createItem(token, {
    name: `${prefix}项目${suffix}`, price: opts.price ?? '88.00', positionId: position.id, required: opts.required ?? true, ...opts.itemExtra
  })
  return { suffix, position, staff, item }
}

export async function seedShop(prefix: string, opts: {
  price?: string
  required?: boolean
  withPhone?: boolean
  roleName?: string
  itemExtra?: Partial<CreateItemOptions>
} = {}) {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const { position, staff, item } = await seedServiceItem(token, prefix, { ...opts, suffix })
  const phone = opts.withPhone === false ? undefined : uniquePhone()
  const customer = await createCustomer(token, `${prefix}顾客${suffix}`, phone ? { phone } : {})
  return { token, suffix, position, staff, item, customer, phone: phone ?? '' }
}

export async function seedCheckedOutOrder(prefix: string, opts: {
  price?: string
  gender?: 'male' | 'female'
  method?: 'cash' | 'wechat'
  withPhone?: boolean
} = {}) {
  const shop = await seedShop(prefix, { price: opts.price ?? '60.00', withPhone: opts.withPhone ?? true })
  const order = await openOrder(shop.token, {
    customerId: shop.customer.id, gender: opts.gender ?? 'female', itemId: shop.item.id, staffId: shop.staff.id
  })
  await checkoutOrder(shop.token, order.id, [{ method: opts.method ?? 'cash', amount: order.net }])
  return { ...shop, order }
}

export async function seedCustomerAndStaff(prefix: string, staffPrefix = '业绩', numberPrefix = '') {
  const token = await ownerToken()
  const suffix = uniqueSuffix()
  const customer = await createCustomer(token, `${prefix}${suffix}`)
  const staff = await createStaff(token, `${staffPrefix}甲${suffix}`, `${numberPrefix}a${suffix}`)
  const second = await createStaff(token, `${staffPrefix}乙${suffix}`, `${numberPrefix}b${suffix}`)
  return { token, suffix, customer, staff, second }
}
