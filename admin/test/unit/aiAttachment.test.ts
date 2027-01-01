import { describe, expect, it } from 'vitest'
import { attachmentKind, defaultContent, fitImage } from '../../app/utils/aiAttachment'

describe('aiAttachment', () => {
  it('图片只缩小不放大，长宽比不变，最长边和总像素都有上限', () => {
    expect(fitImage(800, 600)).toEqual({ width: 800, height: 600 })
    const photo = fitImage(4032, 3024)
    expect(photo.width * photo.height).toBeLessThanOrEqual(2_510_000)
    expect(photo.width / photo.height).toBeCloseTo(4 / 3, 2)
    expect(fitImage(400, 20000)).toEqual({ width: 80, height: 4000 })
  })

  it('没打字时替人说一句：选了技能用技能名，全是图说图，有文件说文件', () => {
    const skill = { name: 'daily_close', title: '日结对账', summary: '', store: false }
    expect(defaultContent([{ kind: 'image' }], skill)).toBe('日结对账')
    expect(defaultContent([{ kind: 'image' }], null)).toBe('看一下这张图')
    expect(defaultContent([{ kind: 'image' }, { kind: 'file' }], null)).toBe('看一下这个文件')
    expect(defaultContent([], null)).toBe('')
  })

  it('按浏览器报的类型分图片和文件', () => {
    expect(attachmentKind({ type: 'image/heic' })).toBe('image')
    expect(attachmentKind({ type: '' })).toBe('file')
  })
})
