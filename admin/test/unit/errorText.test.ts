import { describe, expect, it } from 'vitest'
import { errorText, withStatus } from '~/composables/useApi'
import { safetyLabelText } from '~/utils/safetyLabels'

describe('errorText', () => {
  it('业务规则的中文说明照写', () => {
    expect(errorText({ status: 409, detail: '该时段已有预约或占位' })).toBe('该时段已有预约或占位')
    expect(errorText({ status: 422, detail: 'validation failed', errors: [{ message: '金额须大于 0' }, { message: 'expected string' }] })).toBe('金额须大于 0')
  })

  it('框架自带的英文按状态码换成中文，不给店员看英文', () => {
    expect(errorText({ status: 404, detail: 'not found' })).toBe('记录不存在或已删除，请刷新')
    expect(errorText({ status: 500, detail: 'internal error' })).toBe('服务器出错，请稍后重试')
    expect(errorText({ status: 403, detail: 'permission denied' })).toBe('没有操作权限')
    expect(errorText({ status: 422, detail: 'validation failed', errors: [{ message: 'expected string' }] })).toBe('填写内容有误，请检查')
  })

  it('网关回的 502 没有正文也写服务器出错，原有的说明不动', () => {
    const response = new Response('', { status: 502 })
    expect(errorText(withStatus({ error: undefined, response }).error)).toBe('服务器出错，请稍后重试')
    expect(errorText(withStatus({ error: '<html>Bad Gateway</html>', response }).error)).toBe('服务器出错，请稍后重试')
    expect(errorText(withStatus({ error: { detail: '该时段已有预约' }, response: new Response('', { status: 409 }) }).error)).toBe('该时段已有预约')
  })

  it('认不出的错误写操作失败', () => {
    expect(errorText({ detail: 'boom' })).toBe('操作失败')
    expect(errorText(undefined)).toBe('操作失败')
  })
})

describe('safetyLabelText', () => {
  it('写明是什么和备注，没有备注只写是什么', () => {
    expect(safetyLabelText({ kind: 'allergy', note: '染膏过敏' })).toBe('过敏：染膏过敏')
    expect(safetyLabelText({ kind: 'scalp_sensitive', note: null })).toBe('头皮敏感')
  })
})
