// 收银扫码框和开单弹窗里「认人」的输入框：从框里的字判断是找人还是验券（设计审查 P0-1）。
// 含汉字的是名字；4 位数字是手机尾号；1 开头的 11 位是手机号；其余数字和字母可能是券码，也可能是名字的拼写，两头都查。
export type ScanIntent = 'name' | 'tail' | 'phone' | 'code'

export function scanIntent(raw: string): ScanIntent {
  const value = raw.replace(/[\s-]/g, '')
  if (/\p{Script=Han}/u.test(value)) return 'name'
  if (/^\d{4}$/.test(value)) return 'tail'
  if (/^1\d{10}$/.test(value)) return 'phone'
  return 'code'
}

// 送去查顾客的字：手机号、尾号去掉空格和横线，名字只去头尾空白。
export function scanQuery(raw: string): string {
  return scanIntent(raw) === 'name' ? raw.trim() : raw.replace(/[\s-]/g, '')
}

export const SCAN_INTENT_LABEL: Record<ScanIntent, string> = {
  name: '姓名',
  tail: '手机尾号',
  phone: '手机号',
  code: '券码'
}
