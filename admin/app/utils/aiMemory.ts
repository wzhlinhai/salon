// AI 记忆页用的小工具：文件在页面上叫什么、规矩的字节上限（和后端 MaxMemoryFileBytes 一致）。
import type { components } from '~/utils/api'

export const MEMORY_MAX_BYTES = 16384

// 后端按 UTF-8 字节数限制长度，中文一个字占 3 个字节。
export function utf8Bytes(text: string): number {
  return new TextEncoder().encode(text).length
}

// notes/<名>.md 是「笔记」，progress/<名>.md 是「进行中」，reported.md 是「已经告诉过的」；名字里的横线和下划线换成空格。
export function memoryFileLabel(path: string): string {
  if (path === 'reported.md') return '已经告诉过的'
  const match = /^(notes|progress)\/(.+)\.md$/.exec(path)
  if (!match) return path
  const name = match[2]!.replace(/[-_]+/g, ' ').trim()
  return `${match[1] === 'notes' ? '笔记' : '进行中'} · ${name}`
}

// 记忆的种类在页面上的叫法；instructions.md、index.md、reported.md 没有种类。
export const MEMORY_KIND_LABELS: Record<string, string> = {
  preference: '偏好',
  correction: '纠正过的做法',
  practice: '门店做法',
  progress: '进行中的事'
}

// 人能写的三种（进行中的事由 AI 维护）。
export const MEMORY_WRITABLE_KINDS = ['practice', 'correction', 'preference'] as const

// 谁记下的：人在后台写的、AI 做事时记的、AI 每轮结束后自动记的。
export const MEMORY_SOURCE_LABELS: Record<string, string> = {
  manual: '人写的',
  chat: 'AI 记的',
  auto: 'AI 自动记的'
}

// 人新写的一条用的文件名：后端只认小写字母数字，名字本身不给人看（页面显示正文第一行）。
export function newNotePath(now: Date = new Date()): string {
  return `notes/manual-${now.getTime().toString(36)}.md`
}

type MemoryVersion = Pick<components['schemas']['AIMemoryVersion'], 'action' | 'origin' | 'actor_name' | 'existed'>

// 一个版本在列表上怎么说：谁做了什么。版本里存的是这次改动之前的内容；改动前文件不存在时没有内容。
const VERSION_ACTIONS: Record<MemoryVersion['action'], string> = {
  overwrite: '改了',
  consolidate: '改写了',
  delete: '删了',
  restore: '恢复了旧版'
}
const VERSION_ORIGINS: Record<MemoryVersion['origin'], string> = {
  auto: 'AI 记新内容时',
  consolidate: 'AI 整理记忆时',
  tool: 'AI 做事时',
  manual: ''
}

export function memoryVersionLabel(version: MemoryVersion): string {
  const who = version.origin === 'manual' ? (version.actor_name || '有人') : VERSION_ORIGINS[version.origin]
  // 改动前文件不存在：只有把删掉的文件找回来时会这样。
  if (!version.existed) return `${who}找回了删掉的文件`
  return `${who}${VERSION_ACTIONS[version.action]}`
}
