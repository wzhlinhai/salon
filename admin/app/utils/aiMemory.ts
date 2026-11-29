// AI 记忆页用的小工具：文件在页面上叫什么、规矩的字节上限（和后端 MaxMemoryFileBytes 一致）。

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
