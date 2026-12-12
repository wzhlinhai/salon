import type { components } from '~/utils/api'

export type PageContext = components['schemas']['PageContext']

const PAGE = /^[\p{Script=Han}A-Za-z0-9·]{1,20}$/u
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const DATE = /^\d{4}-\d{2}-\d{2}$/

// 只留格式对的部分：后端按格式拒掉整句话，宁可少带也不能让员工发不出去。
// 种类和编号要一起给才带；什么都没剩就不带。
export function cleanPageContext(ctx: PageContext | undefined): PageContext | undefined {
  if (!ctx) return undefined
  const out: PageContext = {}
  if (ctx.page && PAGE.test(ctx.page)) out.page = ctx.page
  if (ctx.kind && ctx.id && UUID.test(ctx.id)) {
    out.kind = ctx.kind
    out.id = ctx.id
  }
  if (ctx.date && DATE.test(ctx.date)) out.date = ctx.date
  return Object.keys(out).length ? out : undefined
}
