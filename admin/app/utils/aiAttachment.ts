import type { components } from './api'

// AI 对话里随一句话发的图片和文件。不用 Nuxt 的自动导入，单元测试能直接引。
export type AiAttachment = components['schemas']['Attachment']
export type AiSkill = components['schemas']['AISkill']

// 输入框里还没发出去的附件；id 为空是还在上传。
export interface PendingAttachment {
  key: number
  id?: string
  kind: AiAttachment['kind']
  name: string
  truncated: boolean
}

// 和后端一致：一句话最多带几个附件。
export const MAX_ATTACHMENTS = 4
export const IMAGE_ACCEPT = 'image/*'
export const FILE_ACCEPT = '.xlsx,.xlsm,.csv,.tsv,.txt,.md'

// 图片缩到多大再传：大约两百五十万像素，单据上的小字还看得清；很长的截图最长边也不超过 4000。
const MAX_PIXELS = 2_500_000
const MAX_SIDE = 4000

export function fitImage(width: number, height: number): { width: number, height: number } {
  const scale = Math.min(1, MAX_SIDE / Math.max(width, height), Math.sqrt(MAX_PIXELS / (width * height)))
  return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) }
}

export function attachmentKind(file: { type: string }): AiAttachment['kind'] {
  return file.type.startsWith('image/') ? 'image' : 'file'
}

// 没打字就发时替人说的那句话。
export function defaultContent(attachments: readonly { kind: AiAttachment['kind'] }[], skill: AiSkill | null): string {
  if (skill) return skill.title
  if (!attachments.length) return ''
  return attachments.every(a => a.kind === 'image') ? '看一下这张图' : '看一下这个文件'
}

// 图片先在本机重新画成 JPEG 再传：省流量，也去掉照片里的拍摄位置。打不开的格式（如 HEIC）返回 null。
export async function shrinkImage(file: File): Promise<File | null> {
  let bitmap: ImageBitmap
  try {
    bitmap = await createImageBitmap(file)
  } catch {
    return null
  }
  const { width, height } = fitImage(bitmap.width, bitmap.height)
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  const context = canvas.getContext('2d')
  if (!context) return null
  // 透明底在 JPEG 里会变黑，先铺白。
  context.fillStyle = '#fff'
  context.fillRect(0, 0, width, height)
  context.drawImage(bitmap, 0, 0, width, height)
  bitmap.close()
  const blob = await new Promise<Blob | null>(resolve => canvas.toBlob(resolve, 'image/jpeg', 0.85))
  return blob && new File([blob], file.name || '图片.jpg', { type: 'image/jpeg' })
}
